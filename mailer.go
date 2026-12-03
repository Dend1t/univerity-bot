package main

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const (
	mailQueueSize  = 4096
	globalInterval = 40 * time.Millisecond   // ~25 сообщений/с суммарно (лимит TG ~30)
	chatInterval   = 1100 * time.Millisecond // ~1 сообщение/с в один чат
	sendTimeout    = 15 * time.Second
	maxRetries     = 3
)

type mailJob struct {
	chatID int64
	text   string
	markup models.ReplyMarkup
	tries  int
}

// Mailer — общая очередь исходящих пушей: рассылка новых ДЗ + напоминания.
// Хендлер только кладёт задачу в канал и мгновенно возвращается.
type Mailer struct {
	b     *bot.Bot
	store *Store

	q chan mailJob

	mu         sync.Mutex // защищает closed, nextGlobal, last
	closed     bool
	nextGlobal time.Time
	last       map[int64]time.Time

	wg       sync.WaitGroup
	hardCtx  context.Context // отменяется только после drain
	hardStop context.CancelFunc

	sent    atomic.Int64
	failed  atomic.Int64
	dropped atomic.Int64
}

func NewMailer(b *bot.Bot, st *Store) *Mailer {
	ctx, cancel := context.WithCancel(context.Background())
	return &Mailer{
		b: b, store: st,
		q:        make(chan mailJob, mailQueueSize),
		last:     make(map[int64]time.Time),
		hardCtx:  ctx,
		hardStop: cancel,
	}
}

// Push никогда не блокирует: переполнение = дроп, а не тормоз обработчика.
func (m *Mailer) Push(j mailJob) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		m.dropped.Add(1)
		return false
	}
	select {
	case m.q <- j:
		return true
	default:
		m.dropped.Add(1)
		log.Printf("mailer: очередь переполнена, дроп для %d", j.chatID)
		return false
	}
}

func (m *Mailer) Run(workers int) {
	if workers < 1 {
		workers = 1
	}
	for i := 0; i < workers; i++ {
		m.wg.Add(1)
		go m.worker()
	}
	go m.gc()
	log.Printf("mailer: %d воркеров, %s глобально / %s на чат", workers, globalInterval, chatInterval)
}

// Shutdown закрывает приём, досылает остаток очереди и только потом гасит воркеров.
func (m *Mailer) Shutdown(timeout time.Duration) {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		close(m.q)
	}
	pending := len(m.q)
	m.mu.Unlock()

	if pending > 0 {
		log.Printf("mailer: досылаю %d сообщений (до %s)", pending, timeout)
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()

	select {
	case <-done:
	case <-time.After(timeout):
		log.Printf("mailer: таймаут, в очереди осталось %d", len(m.q))
	}
	m.hardStop()
	log.Printf("mailer: отправлено %d, ошибок %d, отброшено %d",
		m.sent.Load(), m.failed.Load(), m.dropped.Load())
}

// ---------------------------------------------------------------- внутреннее

func (m *Mailer) worker() {
	defer m.wg.Done()
	for j := range m.q {
		if !m.sleep(m.schedule(j.chatID)) {
			return // жёсткая остановка после drain
		}
		m.deliver(j)
	}
}

// schedule резервирует слот отправки: max(глобальный лимит, лимит чата).
// Резервирование под мьютексом — поэтому N воркеров не превышают лимиты.
func (m *Mailer) schedule(chatID int64) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	at := m.nextGlobal
	if at.Before(now) {
		at = now
	}
	if t := m.last[chatID].Add(chatInterval); t.After(at) {
		at = t
	}
	m.nextGlobal = at.Add(globalInterval)
	m.last[chatID] = at
	return at.Sub(now)
}

func (m *Mailer) sleep(d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-m.hardCtx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (m *Mailer) deliver(j mailJob) {
	ctx, cancel := context.WithTimeout(m.hardCtx, sendTimeout)
	defer cancel()

	_, err := m.b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:      j.chatID,
		Text:        j.text,
		ParseMode:   models.ParseModeHTML,
		ReplyMarkup: j.markup,
	})
	if err == nil {
		m.sent.Add(1)
		return
	}

	var tooMany *bot.TooManyRequestsError
	switch {
	case errors.Is(err, bot.ErrorForbidden):
		m.failed.Add(1)
		m.store.MarkBlocked(j.chatID) // больше не шлём этому пользователю
		log.Printf("mailer: %d заблокировал бота", j.chatID)

	case errors.As(err, &tooMany):
		if j.tries >= maxRetries {
			m.failed.Add(1)
			log.Printf("mailer: %d — 429, попытки исчерпаны", j.chatID)
			return
		}
		j.tries++
		delay := time.Duration(tooMany.RetryAfter+1) * time.Second
		log.Printf("mailer: 429, повтор через %s", delay)
		time.AfterFunc(delay, func() { m.Push(j) })

	default:
		m.failed.Add(1)
		log.Printf("mailer: отправка в %d: %v", j.chatID, err)
	}
}

// gc чистит таблицу per-chat pacing, чтобы она не росла вечно.
func (m *Mailer) gc() {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-m.hardCtx.Done():
			return
		case <-t.C:
			cutoff := time.Now().Add(-10 * time.Minute)
			m.mu.Lock()
			for id, at := range m.last {
				if at.Before(cutoff) {
					delete(m.last, id)
				}
			}
			m.mu.Unlock()
		}
	}
}

// ---------------------------------------------------------------- напоминания

func (a *app) reminderLoop(ctx context.Context) {
	tick := func() {
		jobs := a.store.ClaimReminders(time.Now())
		if len(jobs) == 0 {
			return
		}
		for _, j := range jobs {
			head := "⏰ <b>Дедлайн через сутки</b>"
			if j.Kind == "2h" {
				head = "⏰ <b>Дедлайн меньше чем через 2 часа</b>"
			}
			a.mailer.Push(mailJob{
				chatID: j.ChatID,
				text:   head + "\n\n" + hwCard(j.HW, false, a.loc),
				markup: pushKB(j.HW),
			})
		}
		log.Printf("напоминания: поставлено в очередь %d", len(jobs))
	}

	tick() // догоняем то, что накопилось за простой
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}
