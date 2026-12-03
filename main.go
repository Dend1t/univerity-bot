package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // TZ работает даже в scratch-образе без системной tzdata

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/joho/godotenv"
)

// ---------------------------------------------------------------- конфиг

type config struct {
	Token       string
	DataFile    string
	TZ          string
	Port        string // "" — health-сервер выключен
	MailWorkers int
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadConfig() (config, error) {
	if err := godotenv.Load(); err != nil {
		log.Println(".env не найден, читаю переменные окружения")
	}

	cfg := config{
		Token:       os.Getenv("TELEGRAM_APITOKEN"),
		DataFile:    envOr("DATA_FILE", "data.json"),
		TZ:          envOr("TZ", "Europe/Moscow"),
		Port:        envOr("PORT", "10000"),
		MailWorkers: 2,
	}
	if cfg.Token == "" {
		return cfg, errors.New("TELEGRAM_APITOKEN не задан")
	}
	if !strings.Contains(cfg.Token, ":") {
		return cfg, errors.New("TELEGRAM_APITOKEN похож на мусор: ожидается вид 123456:AA...")
	}

	if v := os.Getenv("MAIL_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 16 {
			return cfg, fmt.Errorf("MAIL_WORKERS: нужно число 1..16, получено %q", v)
		}
		cfg.MailWorkers = n
	}

	switch strings.ToLower(cfg.Port) {
	case "off", "0", "no":
		cfg.Port = ""
	default:
		if _, err := strconv.Atoi(cfg.Port); err != nil {
			return cfg, fmt.Errorf("PORT: нужно число или off, получено %q", cfg.Port)
		}
	}
	return cfg, nil
}

func loadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		log.Printf("TZ %q не загружена (%v), использую UTC+3", name, err)
		return time.FixedZone("MSK", 3*60*60)
	}
	return loc
}

// ---------------------------------------------------------------- middleware

func recoverMW(next bot.HandlerFunc) bot.HandlerFunc {
	return func(ctx context.Context, b *bot.Bot, u *models.Update) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("panic: %v\n%s", r, debug.Stack())
			}
		}()
		next(ctx, b, u)
	}
}

func privateOnly(next bot.HandlerFunc) bot.HandlerFunc {
	return func(ctx context.Context, b *bot.Bot, u *models.Update) {
		if chat := chatOf(u); chat != nil && chat.Type != "private" {
			if u.Message != nil {
				_, _ = b.SendMessage(ctx, &bot.SendMessageParams{
					ChatID: chat.ID, Text: "🔒 Я работаю только в личных сообщениях.",
				})
			}
			return
		}
		next(ctx, b, u)
	}
}

func logMW(next bot.HandlerFunc) bot.HandlerFunc {
	return func(ctx context.Context, b *bot.Bot, u *models.Update) {
		start := time.Now()
		next(ctx, b, u)
		log.Printf("upd=%d chat=%d за %s", u.ID, chatIDOf(u), time.Since(start))
	}
}

// ---------------------------------------------------------------- health

func startHealthServer(ctx context.Context, port string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Univerity Bot работает!"))
	})

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Println("health-сервер на порту", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("health-сервер: %v", err)
		}
	}()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
}

// ---------------------------------------------------------------- регистрация

func setCommands(ctx context.Context, b *bot.Bot) {
	if _, err := b.SetMyCommands(ctx, &bot.SetMyCommandsParams{
		Commands: []models.BotCommand{
			{Command: "start", Description: "Регистрация / меню"},
			{Command: "help", Description: "Помощь"},
			{Command: "hw", Description: "Домашние задания"},
			{Command: "new", Description: "Создать ДЗ"},
			{Command: "list", Description: "Мои ДЗ и сдача"},
			{Command: "stats", Description: "Статистика"},
			{Command: "profile", Description: "Профиль"},
			{Command: "cancel", Description: "Отменить шаг"},
			{Command: "logout", Description: "Выйти"},
		},
	}); err != nil {
		log.Printf("setMyCommands: %v", err)
	}
}

func registerHandlers(b *bot.Bot, a *app) {
	// FSM первым, но кнопки меню и команды проходят мимо него (см. matchSession).
	b.RegisterHandlerMatchFunc(a.matchSession, a.onStep)

	for _, r := range []struct {
		cmd string
		h   bot.HandlerFunc
	}{
		{"start", a.onStart}, {"help", a.onHelp}, {"cancel", a.onCancel},
		{"new", a.onNewHW}, {"list", a.onMyHW}, {"hw", a.onStudentHW},
		{"stats", a.onStats}, {"profile", a.onProfile}, {"logout", a.onLogout},
	} {
		b.RegisterHandlerMatchFunc(matchCommand(r.cmd), r.h)
	}

	for _, r := range []struct {
		text string
		h    bot.HandlerFunc
	}{
		{btnNewHW, a.onNewHW}, {btnMyHW, a.onMyHW}, {btnHW, a.onStudentHW},
		{btnStats, a.onStats}, {btnProfile, a.onProfile},
		{btnHelp, a.onHelp}, {btnLogout, a.onLogout},
	} {
		b.RegisterHandler(bot.HandlerTypeMessageText, r.text, bot.MatchTypeExact, r.h)
	}

	for _, r := range []struct {
		prefix string
		h      bot.HandlerFunc
	}{
		{"role:", a.onRole}, {"prog:", a.onProgram}, {"subj:", a.onSubject},
		{"aud:", a.onAudience}, {"due:", a.onDue}, {"files:", a.onFilesDone},
	} {
		b.RegisterHandler(bot.HandlerTypeCallbackQueryData, r.prefix, bot.MatchTypePrefix, r.h)
	}

	// ls / open / done / del / yes / edit / fl / logout
	b.RegisterHandlerMatchFunc(a.matchCard, a.onCard)
}

// ---------------------------------------------------------------- запуск

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store := LoadStore(cfg.DataFile)
	a := newApp(store, loadLocation(cfg.TZ))

	if cfg.Port != "" {
		startHealthServer(ctx, cfg.Port)
	}

	b, err := bot.New(cfg.Token,
		bot.WithDefaultHandler(a.fallback),
		bot.WithMiddlewares(recoverMW, privateOnly, logMW),
		bot.WithErrorsHandler(func(err error) { log.Printf("[telegram] %v", err) }),
		bot.WithCheckInitTimeout(10*time.Second),
		// Обработчики последовательны: FSM не гонок. Тяжёлое — в mailer.
		bot.WithWorkers(1),
		bot.WithNotAsyncHandlers(),
	)
	if err != nil {
		return fmt.Errorf("создание бота: %w", err)
	}

	me, err := b.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("getMe (проверь токен и сеть): %w", err)
	}
	log.Printf("авторизован как @%s", me.Username)

	setCommands(ctx, b)
	registerHandlers(b, a)

	a.mailer = NewMailer(b, store)
	a.mailer.Run(cfg.MailWorkers)

	var bg sync.WaitGroup
	bg.Add(2)
	go func() { defer bg.Done(); a.reminderLoop(ctx) }()
	go func() { defer bg.Done(); a.sess.GCLoop(ctx) }()

	port := cfg.Port
	if port == "" {
		port = "off"
	}
	log.Printf("запущен: data=%s tz=%s port=%s, long polling", cfg.DataFile, cfg.TZ, port)

	b.Start(ctx) // блокируется до SIGINT/SIGTERM

	log.Println("останавливаюсь: досылаю очередь и гашу фоновые задачи")
	a.mailer.Shutdown(10 * time.Second)
	bg.Wait()
	log.Println("остановлен")
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("фатально: %v", err)
	}
}
