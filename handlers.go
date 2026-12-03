package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const maxFiles = 10

type app struct {
	store  *Store
	sess   *Sessions
	mailer *Mailer
	loc    *time.Location
}

func newApp(s *Store, loc *time.Location) *app {
	return &app{store: s, sess: NewSessions(), loc: loc}
}

func chatOf(u *models.Update) *models.Chat {
	switch {
	case u.Message != nil:
		return &u.Message.Chat
	case u.EditedMessage != nil:
		return &u.EditedMessage.Chat
	case u.CallbackQuery != nil && u.CallbackQuery.Message.Message != nil:
		return &u.CallbackQuery.Message.Message.Chat
	}
	return nil
}

func chatIDOf(u *models.Update) int64 {
	if c := chatOf(u); c != nil {
		return c.ID
	}
	if u.CallbackQuery != nil {
		return u.CallbackQuery.From.ID
	}
	return 0
}

func commandOf(m *models.Message) string {
	if m == nil {
		return ""
	}
	text, ents := m.Text, m.Entities
	if text == "" {
		text, ents = m.Caption, m.CaptionEntities
	}
	for _, e := range ents {
		if e.Type != models.MessageEntityTypeBotCommand || e.Offset != 0 {
			continue
		}
		if e.Length <= 1 || e.Length > len(text) {
			return ""
		}
		cmd := text[1:e.Length]
		if i := strings.IndexByte(cmd, '@'); i >= 0 {
			cmd = cmd[:i]
		}
		return strings.ToLower(cmd)
	}
	return ""
}

func matchCommand(name string) bot.MatchFunc {
	return func(u *models.Update) bool { return commandOf(u.Message) == name }
}

func cbInt(p []string, i, def int) int {
	if i < len(p) {
		if v, err := strconv.Atoi(p[i]); err == nil {
			return v
		}
	}
	return def
}

func attachmentOf(m *models.Message) (Attachment, bool) {
	if m == nil {
		return Attachment{}, false
	}
	if n := len(m.Photo); n > 0 {
		p := m.Photo[n-1]
		return Attachment{FileID: p.FileID, Kind: "photo", Name: "photo.jpg"}, true
	}
	if m.Document != nil {
		return Attachment{FileID: m.Document.FileID, Kind: "document", Name: m.Document.FileName}, true
	}
	return Attachment{}, false
}

func (a *app) send(ctx context.Context, b *bot.Bot, chatID int64, text string, markup models.ReplyMarkup) {
	_, err := b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID: chatID, Text: text, ParseMode: models.ParseModeHTML, ReplyMarkup: markup,
	})
	if err == nil {
		return
	}
	var tooMany *bot.TooManyRequestsError
	switch {
	case errors.Is(err, bot.ErrorForbidden):
		log.Printf("чат %d: бот заблокирован", chatID)
		a.store.MarkBlocked(chatID)
		a.sess.Clear(chatID)
	case errors.As(err, &tooMany):
		log.Printf("чат %d: 429, retry_after=%d", chatID, tooMany.RetryAfter)
	default:
		log.Printf("отправка в %d: %v", chatID, err)
	}
}

func (a *app) sendFile(ctx context.Context, b *bot.Bot, chatID int64, h Homework, at Attachment) {
	caption := fmt.Sprintf("ДЗ #%d · %s", h.ID, at.Name)
	var err error
	if at.Kind == "photo" {
		_, err = b.SendPhoto(ctx, &bot.SendPhotoParams{
			ChatID: chatID, Photo: &models.InputFileString{Data: at.FileID}, Caption: caption,
		})
	} else {
		_, err = b.SendDocument(ctx, &bot.SendDocumentParams{
			ChatID: chatID, Document: &models.InputFileString{Data: at.FileID}, Caption: caption,
		})
	}
	if err != nil {
		log.Printf("файл в %d: %v", chatID, err)
	}
}

func answer(ctx context.Context, b *bot.Bot, id, text string) {
	if _, err := b.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{
		CallbackQueryID: id, Text: text,
	}); err != nil {
		log.Printf("answerCallback: %v", err)
	}
}

func (a *app) require(ctx context.Context, b *bot.Bot, chatID int64, role Role) (User, bool) {
	u := a.store.User(chatID)
	if u.Role == RoleNone {
		a.send(ctx, b, chatID, "Сначала зарегистрируйся: /start", nil)
		return u, false
	}
	if role != RoleNone && u.Role != role {
		a.send(ctx, b, chatID, "Эта команда доступна другой роли.", kbFor(u))
		return u, false
	}
	return u, true
}

func (a *app) ownHW(usr User) []Homework {
	if usr.Role == RoleTeacher {
		return a.store.HWOfTeacher(usr.TeacherID)
	}
	return a.store.HWOfAuthor(usr.ChatID)
}

func (a *app) onStart(ctx context.Context, b *bot.Bot, u *models.Update) {
	a.start(ctx, b, chatIDOf(u))
}

func (a *app) start(ctx context.Context, b *bot.Bot, chatID int64) {
	a.sess.Clear(chatID)
	usr := a.store.User(chatID)
	if usr.Role != RoleNone {
		a.send(ctx, b, chatID, "С возвращением!\n\n"+a.whoami(usr), kbFor(usr))
		return
	}
	a.send(ctx, b, chatID, "Привет! Я <b>UniverityBot</b>\n\nКто ты?",
		&models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
			{{Text: "Преподаватель", CallbackData: "role:teacher"}},
			{{Text: "Староста / зам", CallbackData: "role:headman"}},
			{{Text: "Студент", CallbackData: "role:student"}},
		}})
}

func (a *app) whoami(u User) string {
	switch u.Role {
	case RoleTeacher:
		t, _ := teacherByID(u.TeacherID)
		return fmt.Sprintf("<b>Преподаватель: %s</b>\nПредмет: %s\nКод: %s", esc(t.Name), esc(t.Subject), esc(t.ID))
	case RoleHeadman:
		role := "Староста"
		if u.Deputy {
			role = "Зам. старосты"
		}
		return fmt.Sprintf("<b>%s</b>\n%s", role, esc(u.Student.String()))
	case RoleStudent:
		return "<b>Студент</b>\n" + esc(u.Student.String())
	}
	return "Гость"
}

func (a *app) onRole(ctx context.Context, b *bot.Bot, u *models.Update) {
	q := u.CallbackQuery
	chatID := chatIDOf(u)
	answer(ctx, b, q.ID, "")
	if a.store.User(chatID).Role != RoleNone {
		a.send(ctx, b, chatID, "Ты уже зарегистрирован. Сменить роль: "+btnLogout, nil)
		return
	}
	switch q.Data {
	case "role:teacher":
		a.sess.Set(chatID, Session{Step: stepTeacherPass})
		a.send(ctx, b, chatID, "Пароль вуза, формат <b>FCS00001</b>.\n<i>Стенд: FCS00001…FCS00005</i>\n\nОтмена — /cancel", nil)
	case "role:headman":
		a.sess.Set(chatID, Session{Step: stepHeadmanPass})
		a.send(ctx, b, chatID,
			"Пароль группы, например <b>ISIT4211</b>:\n"+
				"• ISIT — направление (ISIT, PI, KB, IB, MKN, PRINF)\n"+
				"• 4 — номер группы\n• 2 — курс\n• 1 — подгруппа\n"+
				"• последняя цифра: <b>1</b> — староста, <b>2</b> — зам\n\nОтмена — /cancel", nil)
	case "role:student":
		a.sess.Set(chatID, Session{Step: stepFaculty})
		a.send(ctx, b, chatID, "Укажи <b>факультет</b> (например: ФКН).\n\nОтмена — /cancel", nil)
	}
}

func (a *app) onProgram(ctx context.Context, b *bot.Bot, u *models.Update) {
	q := u.CallbackQuery
	chatID := chatIDOf(u)
	answer(ctx, b, q.ID, "")
	code := strings.TrimPrefix(q.Data, "prog:")
	if _, ok := normalizeProgram(code); !ok {
		return
	}
	s := a.sess.Get(chatID)
	switch s.Step {
	case stepProgram:
		a.setRegProgram(ctx, b, chatID, s, code)
	case stepHWProgram:
		a.setDraftProgram(ctx, b, chatID, s, code)
	}
}

func (a *app) setRegProgram(ctx context.Context, b *bot.Bot, chatID int64, s Session, code string) {
	s.Reg.Program = code
	if s.Fix {
		usr := a.store.User(chatID)
		usr.Student.Program = code
		usr.Student.Group = normalizeGroup(code, usr.Student.Group)
		a.store.PutUser(usr)
		a.sess.Clear(chatID)
		a.send(ctx, b, chatID, "Профиль обновлён!\n\n"+a.whoami(usr), kbFor(usr))
		return
	}
	s.Step = stepCourse
	a.sess.Set(chatID, s)
	a.send(ctx, b, chatID, "Направление: <b>"+esc(programTitle(code))+"</b>\n\nТеперь <b>курс</b> — число 1–6.", nil)
}

func (a *app) setDraftProgram(ctx context.Context, b *bot.Bot, chatID int64, s Session, code string) {
	s.Draft.Program, s.Step = code, stepHWCourse
	a.sess.Set(chatID, s)
	a.askAudience(ctx, b, chatID, s.Draft, "Укажи <b>курс</b> (1–6).", "Всем на направлении")
}

func (a *app) askAudience(ctx context.Context, b *bot.Bot, chatID int64, draft Homework, question, stopText string) {
	a.send(ctx, b, chatID,
		"Аудитория пока: <b>"+esc(draft.Audience())+"</b>\n\n"+question,
		&models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
			{{Text: stopText, CallbackData: "aud:stop"}},
		}})
}

func isAudStep(step string) bool {
	switch step {
	case stepHWFac, stepHWProgram, stepHWCourse, stepHWGroup:
		return true
	}
	return false
}

var navButtons = map[string]bool{
	btnNewHW: true, btnMyHW: true, btnHW: true, btnStats: true,
	btnProfile: true, btnHelp: true, btnLogout: true,
}

func (a *app) matchSession(u *models.Update) bool {
	m := u.Message
	if m == nil {
		return false
	}
	if navButtons[strings.TrimSpace(m.Text)] || commandOf(m) != "" {
		return false
	}
	return a.sess.Get(m.Chat.ID).Step != stepNone
}

func (a *app) onStep(ctx context.Context, b *bot.Bot, u *models.Update) {
	chatID := u.Message.Chat.ID
	s := a.sess.Get(chatID)
	text := strings.TrimSpace(u.Message.Text)

	switch s.Step {
	case stepTeacherPass:
		t, ok := teacherByPassword[strings.ToUpper(text)]
		if !ok {
			a.send(ctx, b, chatID, "Пароль не найден. Пример: <b>FCS00003</b>. Или /cancel.", nil)
			return
		}
		usr := User{ChatID: chatID, Role: RoleTeacher, TeacherID: t.ID}
		a.store.PutUser(usr)
		a.sess.Clear(chatID)
		a.send(ctx, b, chatID, "Вход выполнен!\n\n"+a.whoami(usr), kbFor(usr))

	case stepHeadmanPass:
		p, ok := parseHeadmanPassword(text)
		if !ok {
			a.send(ctx, b, chatID, "Неверный пароль группы. Пример: <b>ISIT4211</b> (староста) или <b>ISIT4212</b> (зам). Или /cancel.", nil)
			return
		}
		usr := User{
			ChatID: chatID, Role: RoleHeadman, Deputy: p.Deputy,
			Student: Student{Program: p.Program, Course: p.Course, Group: p.Group},
		}
		a.store.PutUser(usr)
		a.sess.Set(chatID, Session{Step: stepFaculty, Reg: usr.Student, Fix: true})
		a.send(ctx, b, chatID, "Доступ открыт: <b>"+esc(prettyGroup(p.Group))+"</b>, "+
			esc(programTitle(p.Program))+", "+strconv.Itoa(p.Course)+" курс.\n\nУкажи <b>факультет</b> для профиля.", nil)

	case stepFaculty:
		if text == "" {
			a.send(ctx, b, chatID, "Напиши факультет текстом.", nil)
			return
		}
		if s.Fix {
			usr := a.store.User(chatID)
			usr.Student.Faculty = trunc(text, 64)
			a.store.PutUser(usr)
			a.sess.Clear(chatID)
			a.send(ctx, b, chatID, "Профиль сохранён!\n\n"+a.whoami(usr), kbFor(usr))
			return
		}
		s.Reg.Faculty, s.Step = trunc(text, 64), stepProgram
		a.sess.Set(chatID, s)
		a.send(ctx, b, chatID, "Факультет: <b>"+esc(s.Reg.Faculty)+"</b>\n\nВыбери <b>направление</b>:", programKB(""))

	case stepProgram:
		code, ok := normalizeProgram(text)
		if !ok {
			a.send(ctx, b, chatID, "Выбери направление кнопкой или напиши: ИСИТ, ПИ, КБ, ИБ, МКН, ПРИНФ.", programKB(""))
			return
		}
		a.setRegProgram(ctx, b, chatID, s, code)

	case stepCourse:
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 6 {
			a.send(ctx, b, chatID, "Курс — число от 1 до 6.", nil)
			return
		}
		s.Reg.Course, s.Step = n, stepGroup
		a.sess.Set(chatID, s)
		a.send(ctx, b, chatID, "Курс: <b>"+strconv.Itoa(n)+"</b>\n\nТеперь <b>группа</b>: три цифры (например <b>421</b>).", nil)

	case stepGroup:
		g := normalizeGroup(s.Reg.Program, text)
		if g == "" {
			a.send(ctx, b, chatID, "Напиши группу, например <b>421</b> (номер, курс, подгруппа).", nil)
			return
		}
		if c := CourseOfGroup(g); c != s.Reg.Course {
			a.send(ctx, b, chatID, fmt.Sprintf(
				"Группа <b>%s</b> — это <b>%d</b> курс, а ты указал %d.\nПришли другую группу или начни заново: /start",
				esc(prettyGroup(g)), c, s.Reg.Course), nil)
			return
		}
		s.Reg.Group = g
		usr := User{ChatID: chatID, Role: RoleStudent, Student: s.Reg}
		a.store.PutUser(usr)
		a.sess.Clear(chatID)
		a.send(ctx, b, chatID, "Регистрация завершена!\n\n"+a.whoami(usr)+"\n\nЖми «"+btnHW+"».", kbFor(usr))

	case stepHWFac:
		if text == "" {
			a.send(ctx, b, chatID, "Напиши факультет текстом.", nil)
			return
		}
		s.Draft.Faculty, s.Step = trunc(text, 64), stepHWProgram
		a.sess.Set(chatID, s)
		a.send(ctx, b, chatID, "Аудитория: <b>"+esc(s.Draft.Audience())+"</b>\n\nВыбери <b>направление</b>:", programKB("Всем на факультете"))

	case stepHWProgram:
		code, ok := normalizeProgram(text)
		if !ok {
			a.send(ctx, b, chatID, "Выбери направление кнопкой.", programKB("Всем на направлении"))
			return
		}
		a.setDraftProgram(ctx, b, chatID, s, code)

	case stepHWCourse:
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 6 {
			a.send(ctx, b, chatID, "Курс — число от 1 до 6.", nil)
			return
		}
		s.Draft.Course, s.Step = n, stepHWGroup
		a.sess.Set(chatID, s)
		a.askAudience(ctx, b, chatID, s.Draft, "Укажи <b>группу</b> (например 421).", "Всем группам курса")

	case stepHWGroup:
		g := normalizeGroup(s.Draft.Program, text)
		if g == "" {
			a.send(ctx, b, chatID, "Напиши группу, например <b>421</b>.", nil)
			return
		}
		s.Draft.Group, s.Step = g, stepHWText
		a.sess.Set(chatID, s)
		a.send(ctx, b, chatID, "Аудитория: <b>"+esc(s.Draft.Audience())+"</b>\n\nОтправь <b>текст задания</b>.\nОтмена — /cancel", nil)

	case stepHWText:
		if text == "" {
			a.send(ctx, b, chatID, "Пустое задание. Пришли текст или /cancel.", nil)
			return
		}
		s.Draft.Text, s.Step = trunc(text, 3000), stepHWDue
		a.sess.Set(chatID, s)
		a.send(ctx, b, chatID, "<b>Дедлайн</b>: выбери кнопкой или напиши.\n\n"+
			"Примеры: <b>15.12</b>, <b>15.12 23:59</b>, <b>завтра</b>, <b>+3</b>", dueKB())

	case stepHWDue:
		t, ok := parseDue(text, time.Now(), a.loc)
		if !ok {
			a.send(ctx, b, chatID, "Не понял дату. Примеры: <b>15.12</b>, <b>15.12 23:59</b>, <b>завтра</b>, <b>+3</b>.\nИли выбери кнопкой.", dueKB())
			return
		}
		a.setDue(ctx, b, chatID, s, t)

	case stepHWFiles:
		if at, ok := attachmentOf(u.Message); ok {
			if len(s.Draft.Attachments) >= maxFiles {
				a.send(ctx, b, chatID, fmt.Sprintf("Максимум %d файлов. Жми «Опубликовать».", maxFiles), filesKB())
				return
			}
			s.Draft.Attachments = append(s.Draft.Attachments, at)
			a.sess.Set(chatID, s)
			a.send(ctx, b, chatID, fmt.Sprintf("Добавлено файлов: %d/%d.\nПришли ещё или публикуй.",
				len(s.Draft.Attachments), maxFiles), filesKB())
			return
		}
		switch strings.ToLower(text) {
		case "готово", "далее", "ок", "публикуй", "да":
			a.publish(ctx, b, chatID)
			return
		}
		a.send(ctx, b, chatID, "Пришли фото/документ или нажми «Опубликовать».", filesKB())

	case stepHWEdit:
		if text == "" {
			a.send(ctx, b, chatID, "Пустой текст. Пришли новый вариант или /cancel.", nil)
			return
		}
		usr := a.store.User(chatID)
		if err := a.store.EditTextBy(usr, s.HWID, trunc(text, 3000)); err != nil {
			a.sess.Clear(chatID)
			a.send(ctx, b, chatID, esc(err.Error()), kbFor(usr))
			return
		}
		h, _ := a.store.HWByID(s.HWID)
		a.sess.Clear(chatID)
		a.send(ctx, b, chatID, "Обновлено!\n\n"+hwCard(h, false, a.loc), kbFor(usr))
	}
}

func (a *app) setDue(ctx context.Context, b *bot.Bot, chatID int64, s Session, due time.Time) {
	s.Draft.DueAt, s.Step = due, stepHWFiles
	a.sess.Set(chatID, s)
	label := "без срока"
	if !due.IsZero() {
		label = due.In(a.loc).Format("02.01.2006 15:04")
	}
	a.send(ctx, b, chatID, "Дедлайн: <b>"+esc(label)+"</b>\n\n"+
		"Пришли фото или документ к заданию (до 10 шт.) — или сразу публикуй.", filesKB())
}

func (a *app) onDue(ctx context.Context, b *bot.Bot, u *models.Update) {
	q := u.CallbackQuery
	chatID := chatIDOf(u)
	s := a.sess.Get(chatID)
	if s.Step != stepHWDue {
		answer(ctx, b, q.ID, "Шаг устарел")
		return
	}
	now := time.Now().In(a.loc)
	eod := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 0, 0, a.loc)
	}
	var due time.Time
	switch strings.TrimPrefix(q.Data, "due:") {
	case "today":
		due = eod(now)
	case "tomorrow":
		due = eod(now.AddDate(0, 0, 1))
	case "3d":
		due = eod(now.AddDate(0, 0, 3))
	case "7d":
		due = eod(now.AddDate(0, 0, 7))
	case "none":
		due = time.Time{}
	default:
		answer(ctx, b, q.ID, "Неизвестный вариант")
		return
	}
	answer(ctx, b, q.ID, "")
	a.setDue(ctx, b, chatID, s, due)
}

func (a *app) onFilesDone(ctx context.Context, b *bot.Bot, u *models.Update) {
	q := u.CallbackQuery
	chatID := chatIDOf(u)
	if a.sess.Get(chatID).Step != stepHWFiles {
		answer(ctx, b, q.ID, "Шаг устарел")
		return
	}
	answer(ctx, b, q.ID, "")
	a.publish(ctx, b, chatID)
}

func (a *app) publish(ctx context.Context, b *bot.Bot, chatID int64) {
	usr := a.store.User(chatID)
	s := a.sess.Get(chatID)
	if !usr.CanPublish() {
		a.sess.Clear(chatID)
		a.send(ctx, b, chatID, "Нет прав на публикацию.", kbFor(usr))
		return
	}
	h := s.Draft
	h.AuthorChatID = chatID
	if usr.Role == RoleTeacher {
		t, _ := teacherByID(usr.TeacherID)
		h.TeacherID, h.Subject = t.ID, t.Subject
	} else {
		h.Program, h.Course, h.Group = usr.Student.Program, usr.Student.Course, usr.Student.Group
		h.Faculty = ""
	}
	if h.Subject == "" {
		h.Subject = "Объявление группы"
	}
	h = a.store.AddHW(h)
	a.sess.Clear(chatID)

	ids := a.store.Audience(h, chatID)
	a.send(ctx, b, chatID, fmt.Sprintf("Опубликовано. Получателей: <b>%d</b>\n\n", len(ids))+
		hwCard(h, false, a.loc), cardKB(h, usr, false, ctxDash, 0))

	if a.mailer == nil {
		return
	}
	text := "<b>Новое задание</b>\n\n" + hwCard(h, false, a.loc)
	for _, id := range ids {
		a.mailer.Push(mailJob{chatID: id, text: text, markup: pushKB(h)})
	}
}

func (a *app) onNewHW(ctx context.Context, b *bot.Bot, u *models.Update) {
	a.startNewHW(ctx, b, chatIDOf(u))
}

func (a *app) startNewHW(ctx context.Context, b *bot.Bot, chatID int64) {
	usr, ok := a.require(ctx, b, chatID, RoleNone)
	if !ok {
		return
	}
	a.sess.Clear(chatID)
	switch usr.Role {
	case RoleHeadman:
		a.startHeadmanHW(ctx, b, chatID)
	case RoleTeacher:
		a.send(ctx, b, chatID, "Кому назначить задание?", &models.InlineKeyboardMarkup{
			InlineKeyboard: [][]models.InlineKeyboardButton{
				{{Text: "Всем студентам", CallbackData: "aud:all"}},
				{{Text: "Выбрать аудиторию", CallbackData: "aud:pick"}},
			}})
	default:
		a.send(ctx, b, chatID, "Публиковать ДЗ могут преподаватель и староста.", kbFor(usr))
	}
}

func (a *app) startHeadmanHW(ctx context.Context, b *bot.Bot, chatID int64) {
	usr := a.store.User(chatID)
	if usr.Role != RoleHeadman {
		return
	}
	subs := append(subjects(), "Объявление группы")
	var rows [][]models.InlineKeyboardButton
	for i, s := range subs {
		rows = append(rows, []models.InlineKeyboardButton{{Text: s, CallbackData: "subj:" + strconv.Itoa(i)}})
	}
	a.sess.Set(chatID, Session{Draft: Homework{
		Program: usr.Student.Program, Course: usr.Student.Course, Group: usr.Student.Group,
	}})
	a.send(ctx, b, chatID, "Задание для группы <b>"+esc(prettyGroup(usr.Student.Group))+
		"</b>\n\nВыбери предмет:", &models.InlineKeyboardMarkup{InlineKeyboard: rows})
}

func (a *app) onSubject(ctx context.Context, b *bot.Bot, u *models.Update) {
	q := u.CallbackQuery
	chatID := chatIDOf(u)
	answer(ctx, b, q.ID, "")
	usr := a.store.User(chatID)
	if usr.Role != RoleHeadman {
		return
	}
	idx, err := strconv.Atoi(strings.TrimPrefix(q.Data, "subj:"))
	subs := append(subjects(), "Объявление группы")
	if err != nil || idx < 0 || idx >= len(subs) {
		return
	}
	s := a.sess.Get(chatID)
	s.Draft = Homework{
		Subject: subs[idx],
		Program: usr.Student.Program, Course: usr.Student.Course, Group: usr.Student.Group,
	}
	s.Step = stepHWText
	a.sess.Set(chatID, s)
	a.send(ctx, b, chatID, "Предмет: <b>"+esc(subs[idx])+"</b>\nАудитория: <b>"+
		esc(s.Draft.Audience())+"</b>\n\nОтправь <b>текст задания</b>.\nОтмена — /cancel", nil)
}

func (a *app) onAudience(ctx context.Context, b *bot.Bot, u *models.Update) {
	q := u.CallbackQuery
	chatID := chatIDOf(u)
	answer(ctx, b, q.ID, "")
	if _, ok := a.require(ctx, b, chatID, RoleTeacher); !ok {
		return
	}
	switch q.Data {
	case "aud:all":
		a.sess.Set(chatID, Session{Step: stepHWText})
		a.send(ctx, b, chatID, "Аудитория: <b>все студенты</b>\n\nОтправь <b>текст задания</b>.\nОтмена — /cancel", nil)
	case "aud:pick":
		a.sess.Set(chatID, Session{Step: stepHWFac})
		a.askAudience(ctx, b, chatID, Homework{}, "Укажи <b>факультет</b>.", "Всем студентам")
	case "aud:stop":
		s := a.sess.Get(chatID)
		if !isAudStep(s.Step) {
			answer(ctx, b, q.ID, "Выбор аудитории завершён")
			return
		}
		s.Step = stepHWText
		a.sess.Set(chatID, s)
		a.send(ctx, b, chatID, "Аудитория: <b>"+esc(s.Draft.Audience())+"</b>\n\nОтправь <b>текст задания</b>.\nОтмена — /cancel", nil)
	}
}

func (a *app) onStudentHW(ctx context.Context, b *bot.Bot, u *models.Update) {
	a.showBoard(ctx, b, chatIDOf(u))
}

func (a *app) onMyHW(ctx context.Context, b *bot.Bot, u *models.Update) {
	a.showDash(ctx, b, chatIDOf(u))
}

func (a *app) showBoard(ctx context.Context, b *bot.Bot, chatID int64) {
	usr, ok := a.require(ctx, b, chatID, RoleNone)
	if !ok {
		return
	}
	if usr.Role == RoleTeacher {
		a.showDash(ctx, b, chatID)
		return
	}
	if usr.Student.Program == "" {
		a.sess.Set(chatID, Session{Step: stepProgram, Reg: usr.Student, Fix: true})
		a.send(ctx, b, chatID, "Уточни <b>направление</b>:", programKB(""))
		return
	}
	text, markup := a.renderList(usr, ctxAll, 0)
	a.send(ctx, b, chatID, text, markup)
}

func (a *app) showDash(ctx context.Context, b *bot.Bot, chatID int64) {
	usr, ok := a.require(ctx, b, chatID, RoleNone)
	if !ok {
		return
	}
	if !usr.CanPublish() {
		a.send(ctx, b, chatID, "Раздел доступен преподавателю и старосте.", kbFor(usr))
		return
	}
	text, markup := a.renderList(usr, ctxDash, 0)
	a.send(ctx, b, chatID, text, markup)
}

func (a *app) listFor(usr User, mode int) []Homework {
	if mode == ctxDash {
		return a.ownHW(usr)
	}
	list := a.store.HWForStudent(usr.Student)
	if mode == ctxUndone {
		out := make([]Homework, 0, len(list))
		for _, h := range list {
			if !hasID(usr.Done, h.ID) {
				out = append(out, h)
			}
		}
		return out
	}
	return list
}

func (a *app) renderList(usr User, mode, page int) (string, *models.InlineKeyboardMarkup) {
	list := a.listFor(usr, mode)
	pages := (len(list) + pageSize - 1) / pageSize
	if pages == 0 {
		pages = 1
	}
	if page < 0 {
		page = 0
	}
	if page > pages-1 {
		page = pages - 1
	}

	var sb strings.Builder
	if mode == ctxDash {
		sb.WriteString("<b>Мои задания</b>")
	} else {
		sb.WriteString("<b>Задания</b> · " + esc(prettyGroup(usr.Student.Group)))
		if mode == ctxUndone {
			sb.WriteString(" · только несданные")
		}
	}
	sb.WriteString(fmt.Sprintf("\nВсего: %d · стр. %d/%d\n", len(list), page+1, pages))
	if len(list) == 0 {
		sb.WriteString("\nПока пусто")
	}

	var rows [][]models.InlineKeyboardButton
	var row []models.InlineKeyboardButton
	end := (page + 1) * pageSize
	if end > len(list) {
		end = len(list)
	}
	for _, h := range list[page*pageSize : end] {
		var label string
		if mode == ctxDash {
			d, t := a.store.DoneStats(h)
			sb.WriteString(fmt.Sprintf("\n<b>#%d</b> %s\nСдали: %d из %d · %s\n",
				h.ID, esc(trunc(h.Subject, 30)), d, t, esc(dueLabel(h, a.loc))))
			label = fmt.Sprintf("#%d", h.ID)
		} else {
			mark := "[ ]"
			if hasID(usr.Done, h.ID) {
				mark = "[x]"
			}
			sb.WriteString(fmt.Sprintf("\n%s <b>#%d</b> %s\nСрок: %s\n",
				mark, h.ID, esc(trunc(h.Subject, 30)), esc(dueLabel(h, a.loc))))
			label = fmt.Sprintf("%s #%d", mark, h.ID)
		}
		row = append(row, models.InlineKeyboardButton{
			Text: label, CallbackData: fmt.Sprintf("open:%d:%d:%d", h.ID, mode, page),
		})
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}

	var nav []models.InlineKeyboardButton
	if page > 0 {
		nav = append(nav, models.InlineKeyboardButton{Text: "Назад", CallbackData: fmt.Sprintf("ls:%d:%d", mode, page-1)})
	}
	nav = append(nav, models.InlineKeyboardButton{Text: "Обновить", CallbackData: fmt.Sprintf("ls:%d:%d", mode, page)})
	if page+1 < pages {
		nav = append(nav, models.InlineKeyboardButton{Text: "Вперёд", CallbackData: fmt.Sprintf("ls:%d:%d", mode, page+1)})
	}
	rows = append(rows, nav)

	if mode != ctxDash {
		if mode == ctxAll {
			rows = append(rows, []models.InlineKeyboardButton{{Text: "Только несданные", CallbackData: "ls:1:0"}})
		} else {
			rows = append(rows, []models.InlineKeyboardButton{{Text: "Показать все", CallbackData: "ls:0:0"}})
		}
	} else {
		sb.WriteString("\n<i>«из N» — зарегистрированные в боте студенты аудитории.</i>")
	}
	return sb.String(), &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (a *app) renderCard(usr User, h Homework, mode, page int) (string, *models.InlineKeyboardMarkup) {
	done := hasID(usr.Done, h.ID)
	text := hwCard(h, done, a.loc)
	if mode == ctxDash || CanManage(usr, h) {
		d, t := a.store.DoneStats(h)
		text += fmt.Sprintf("\n\nСдали: <b>%d</b> из %d (%d%%)", d, t, pct(d, t))
	}
	if n := len(h.Attachments); n > 0 {
		text += fmt.Sprintf("\nВложений: %d", n)
	}
	return text, cardKB(h, usr, done, mode, page)
}

func (a *app) matchCard(u *models.Update) bool {
	if u.CallbackQuery == nil {
		return false
	}
	for _, p := range []string{"ls:", "open:", "done:", "del:", "yes:", "edit:", "fl:", "logout:"} {
		if strings.HasPrefix(u.CallbackQuery.Data, p) {
			return true
		}
	}
	return false
}

func (a *app) onCard(ctx context.Context, b *bot.Bot, u *models.Update) {
	q := u.CallbackQuery
	chatID := chatIDOf(u)
	p := strings.Split(q.Data, ":")
	usr := a.store.User(chatID)

	msgID := 0
	if q.Message.Message != nil {
		msgID = q.Message.Message.ID
	}
	edit := func(text string, markup *models.InlineKeyboardMarkup) {
		if msgID == 0 {
			a.send(ctx, b, chatID, text, markup)
			return
		}
		if _, err := b.EditMessageText(ctx, &bot.EditMessageTextParams{
			ChatID: chatID, MessageID: msgID, Text: text,
			ParseMode: models.ParseModeHTML, ReplyMarkup: markup,
		}); err != nil && !strings.Contains(err.Error(), "not modified") {
			log.Printf("edit в %d: %v", chatID, err)
		}
	}

	if p[0] != "logout" && usr.Role == RoleNone {
		answer(ctx, b, q.ID, "Сначала /start")
		return
	}
	mode, page := cbInt(p, 2, 0), cbInt(p, 3, 0)
	if usr.Role == RoleTeacher && mode != ctxDash {
		mode = ctxDash
	}

	switch p[0] {
	case "ls":
		answer(ctx, b, q.ID, "")
		edit(a.renderList(usr, cbInt(p, 1, 0), cbInt(p, 2, 0)))

	case "open":
		id := cbInt(p, 1, 0)
		h, ok := a.store.HWByID(id)
		if !ok {
			answer(ctx, b, q.ID, "Задание удалено")
			edit(a.renderList(usr, mode, page))
			return
		}
		answer(ctx, b, q.ID, "")
		edit(a.renderCard(usr, h, mode, page))

	case "done":
		id := cbInt(p, 1, 0)
		done, err := a.store.ToggleDone(chatID, id)
		if err != nil {
			answer(ctx, b, q.ID, err.Error())
			return
		}
		if done {
			answer(ctx, b, q.ID, "Отмечено")
		} else {
			answer(ctx, b, q.ID, "Отметка снята")
		}
		usr = a.store.User(chatID)
		h, ok := a.store.HWByID(id)
		if !ok {
			edit(a.renderList(usr, mode, page))
			return
		}
		edit(a.renderCard(usr, h, mode, page))

	case "del":
		id := cbInt(p, 1, 0)
		h, ok := a.store.HWByID(id)
		if !ok || !CanManage(usr, h) {
			answer(ctx, b, q.ID, "Нет прав или задание удалено")
			return
		}
		answer(ctx, b, q.ID, "")
		edit(hwCard(h, false, a.loc)+"\n\n<b>Удалить задание?</b>", confirmKB(id, mode, page))

	case "yes":
		id := cbInt(p, 1, 0)
		if err := a.store.DeleteHWBy(usr, id); err != nil {
			answer(ctx, b, q.ID, err.Error())
			return
		}
		a.sess.Clear(chatID)
		answer(ctx, b, q.ID, "Удалено")
		edit(a.renderList(usr, mode, page))

	case "edit":
		id := cbInt(p, 1, 0)
		h, ok := a.store.HWByID(id)
		if !ok || !CanManage(usr, h) {
			answer(ctx, b, q.ID, "Нет прав или задание удалено")
			return
		}
		a.sess.Set(chatID, Session{Step: stepHWEdit, HWID: id})
		answer(ctx, b, q.ID, "Жду новый текст")
		a.send(ctx, b, chatID, fmt.Sprintf("Пришли новый текст для ДЗ #%d.\nОтмена — /cancel", id), nil)

	case "fl":
		id := cbInt(p, 1, 0)
		h, ok := a.store.HWByID(id)
		if !ok {
			answer(ctx, b, q.ID, "Задание удалено")
			return
		}
		answer(ctx, b, q.ID, "Отправляю файлы")
		for _, at := range h.Attachments {
			a.sendFile(ctx, b, chatID, h, at)
		}

	case "logout":
		if len(p) > 1 && p[1] == "yes" {
			a.store.DropUser(chatID)
			a.sess.Clear(chatID)
			answer(ctx, b, q.ID, "Профиль удалён")
			edit("Ты вышел. Профиль и отметки о сдаче удалены.", nil)
			a.start(ctx, b, chatID)
			return
		}
		answer(ctx, b, q.ID, "Отменено")
		edit("Выход отменён.", nil)
	}
}

func (a *app) onProfile(ctx context.Context, b *bot.Bot, u *models.Update) {
	chatID := chatIDOf(u)
	usr, ok := a.require(ctx, b, chatID, RoleNone)
	if !ok {
		return
	}
	extra := ""
	switch usr.Role {
	case RoleTeacher:
		extra = fmt.Sprintf("Опубликовано заданий: %d", len(a.store.HWOfTeacher(usr.TeacherID)))
	case RoleHeadman:
		extra = fmt.Sprintf("Своих записей: %d", len(a.store.HWOfAuthor(chatID)))
	default:
		extra = fmt.Sprintf("Отмечено выполненных: %d", len(usr.Done))
	}
	a.send(ctx, b, chatID, a.whoami(usr)+"\n"+esc(extra), kbFor(usr))
}

func (a *app) onStats(ctx context.Context, b *bot.Bot, u *models.Update) {
	chatID := chatIDOf(u)
	usr, ok := a.require(ctx, b, chatID, RoleNone)
	if !ok {
		return
	}
	var list []Homework
	title := "Мой прогресс по предметам"
	if usr.CanPublish() {
		title = "Сдача по моим заданиям"
		list = a.ownHW(usr)
	} else {
		list = a.store.HWForStudent(usr.Student)
	}
	if len(list) == 0 {
		a.send(ctx, b, chatID, "Пока нечего показывать.", kbFor(usr))
		return
	}
	agg := map[string][2]int{}
	var order []string
	for _, h := range list {
		if _, seen := agg[h.Subject]; !seen {
			order = append(order, h.Subject)
		}
		v := agg[h.Subject]
		if usr.CanPublish() {
			d, t := a.store.DoneStats(h)
			v[0] += d
			v[1] += t
		} else {
			v[1]++
			if hasID(usr.Done, h.ID) {
				v[0]++
			}
		}
		agg[h.Subject] = v
	}
	var sb strings.Builder
	sb.WriteString("<b>" + esc(title) + "</b>\n")
	td, tt := 0, 0
	for _, s := range order {
		v := agg[s]
		td += v[0]
		tt += v[1]
		sb.WriteString(fmt.Sprintf("\n%s — <b>%d</b> из %d (%d%%)", esc(s), v[0], v[1], pct(v[0], v[1])))
	}
	sb.WriteString(fmt.Sprintf("\n\n<b>Итого: %d из %d (%d%%)</b>", td, tt, pct(td, tt)))
	a.send(ctx, b, chatID, sb.String(), kbFor(usr))
}

func (a *app) onLogout(ctx context.Context, b *bot.Bot, u *models.Update) {
	chatID := chatIDOf(u)
	a.send(ctx, b, chatID, "Выйти? Профиль и все отметки о сдаче будут удалены.",
		&models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{
			{Text: "Да, выйти", CallbackData: "logout:yes"},
			{Text: "Остаться", CallbackData: "logout:no"},
		}}})
}

func (a *app) onCancel(ctx context.Context, b *bot.Bot, u *models.Update) {
	chatID := chatIDOf(u)
	a.sess.Clear(chatID)
	a.send(ctx, b, chatID, "Действие отменено.", kbFor(a.store.User(chatID)))
}

func (a *app) onHelp(ctx context.Context, b *bot.Bot, u *models.Update) {
	chatID := chatIDOf(u)
	usr := a.store.User(chatID)
	text := "<b>Помощь</b>\n\n/start — меню / смена роли\n/help — справка\n/cancel — отменить шаг\n"
	switch usr.Role {
	case RoleTeacher:
		text += "\n<b>Преподаватель:</b>\n/new — ДЗ: аудитория, текст, дедлайн, файлы\n/list — мои ДЗ и сдача\n/stats — статистика"
	case RoleHeadman:
		text += "\n<b>Староста:</b>\n/new — ДЗ своей группе\n/hw — задания группы\n/list — мои записи\n/stats — статистика"
	case RoleStudent:
		text += "\n<b>Студент:</b>\n/hw — задания, пагинация и фильтр несданных\n/stats — мой прогресс\n/profile — профиль"
	default:
		text += "\nСначала зарегистрируйся: /start"
	}
	text += "\n\nО новых ДЗ и дедлайнах (за 24 ч и за 2 ч) я напомню сам."
	a.send(ctx, b, chatID, text, kbFor(usr))
}

func (a *app) fallback(ctx context.Context, b *bot.Bot, u *models.Update) {
	if u.Message == nil {
		return
	}
	chatID := u.Message.Chat.ID
	if commandOf(u.Message) != "" {
		a.send(ctx, b, chatID, "Неизвестная команда. Используй /help", nil)
		return
	}
	if a.store.User(chatID).Role == RoleNone {
		a.send(ctx, b, chatID, "Нажми /start, чтобы зарегистрироваться.", nil)
	}
}
