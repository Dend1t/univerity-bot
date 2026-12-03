package main

import (
	"fmt"
	"html"
	"time"

	"github.com/go-telegram/bot/models"
)

const (
	btnNewHW   = "Новое ДЗ"
	btnMyHW    = "Мои ДЗ"
	btnHW      = "Домашние задания"
	btnStats   = "Статистика"
	btnProfile = "Профиль"
	btnHelp    = "Помощь"
	btnLogout  = "Выйти"
)

const pageSize = 8

const (
	ctxAll    = 0
	ctxUndone = 1
	ctxDash   = 2
)

func esc(s string) string { return html.EscapeString(s) }

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

func pct(done, total int) int {
	if total <= 0 {
		return 0
	}
	return done * 100 / total
}

func dueLabel(h Homework, loc *time.Location) string {
	if h.DueAt.IsZero() {
		return "без срока"
	}
	t := h.DueAt.In(loc)
	if t.Before(time.Now()) {
		return "просрочено (" + t.Format("02.01 15:04") + ")"
	}
	return "до " + t.Format("02.01 15:04")
}

func hwCard(h Homework, done bool, loc *time.Location) string {
	mark := ""
	if done {
		mark = "\n\n<b>Выполнено</b>"
	}
	return fmt.Sprintf("<b>%s</b> · ДЗ #%d\n<i>%s</i>\n\n%s\n\nСоздано: %s\nСрок: %s%s",
		esc(h.Subject), h.ID, esc(h.Audience()), esc(h.Text),
		h.CreatedAt.In(loc).Format("02.01.2006 15:04"), esc(dueLabel(h, loc)), mark)
}

func kb(rows ...[]models.KeyboardButton) *models.ReplyKeyboardMarkup {
	return &models.ReplyKeyboardMarkup{Keyboard: rows, ResizeKeyboard: true, IsPersistent: true}
}

func kbFor(u User) models.ReplyMarkup {
	switch u.Role {
	case RoleTeacher:
		return kb(
			[]models.KeyboardButton{{Text: btnNewHW}, {Text: btnMyHW}},
			[]models.KeyboardButton{{Text: btnStats}, {Text: btnProfile}},
			[]models.KeyboardButton{{Text: btnHelp}, {Text: btnLogout}},
		)
	case RoleHeadman:
		return kb(
			[]models.KeyboardButton{{Text: btnHW}, {Text: btnNewHW}},
			[]models.KeyboardButton{{Text: btnMyHW}, {Text: btnStats}},
			[]models.KeyboardButton{{Text: btnProfile}, {Text: btnLogout}},
		)
	case RoleStudent:
		return kb(
			[]models.KeyboardButton{{Text: btnHW}},
			[]models.KeyboardButton{{Text: btnStats}, {Text: btnProfile}},
			[]models.KeyboardButton{{Text: btnHelp}, {Text: btnLogout}},
		)
	}
	return &models.ReplyKeyboardRemove{RemoveKeyboard: true}
}

func programKB(stopText string) *models.InlineKeyboardMarkup {
	var rows [][]models.InlineKeyboardButton
	var row []models.InlineKeyboardButton
	for i, p := range programs {
		row = append(row, models.InlineKeyboardButton{Text: p.Title, CallbackData: "prog:" + p.Code})
		if len(row) == 3 || i == len(programs)-1 {
			rows = append(rows, row)
			row = nil
		}
	}
	if stopText != "" {
		rows = append(rows, []models.InlineKeyboardButton{{Text: stopText, CallbackData: "aud:stop"}})
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func dueKB() *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
		{{Text: "Сегодня 23:59", CallbackData: "due:today"}, {Text: "Завтра 23:59", CallbackData: "due:tomorrow"}},
		{{Text: "Через 3 дня", CallbackData: "due:3d"}, {Text: "Через неделю", CallbackData: "due:7d"}},
		{{Text: "Без дедлайна", CallbackData: "due:none"}},
	}}
}

func filesKB() *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
		{{Text: "Опубликовать", CallbackData: "files:done"}},
	}}
}

func cardKB(h Homework, usr User, done bool, mode, page int) *models.InlineKeyboardMarkup {
	var rows [][]models.InlineKeyboardButton
	if usr.IsLearner() && h.Matches(usr.Student) {
		label := "Отметить выполненным"
		if done {
			label = "Снять отметку"
		}
		rows = append(rows, []models.InlineKeyboardButton{
			{Text: label, CallbackData: fmt.Sprintf("done:%d:%d:%d", h.ID, mode, page)},
		})
	}
	if n := len(h.Attachments); n > 0 {
		rows = append(rows, []models.InlineKeyboardButton{
			{Text: fmt.Sprintf("Файлы (%d)", n), CallbackData: fmt.Sprintf("fl:%d", h.ID)},
		})
	}
	if CanManage(usr, h) {
		rows = append(rows, []models.InlineKeyboardButton{
			{Text: "Изменить", CallbackData: fmt.Sprintf("edit:%d", h.ID)},
			{Text: "Удалить", CallbackData: fmt.Sprintf("del:%d:%d:%d", h.ID, mode, page)},
		})
	}
	rows = append(rows, []models.InlineKeyboardButton{
		{Text: "К списку", CallbackData: fmt.Sprintf("ls:%d:%d", mode, page)},
	})
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func confirmKB(id, mode, page int) *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{
		{
			{Text: "Да, удалить", CallbackData: fmt.Sprintf("yes:%d:%d:%d", id, mode, page)},
			{Text: "Отмена", CallbackData: fmt.Sprintf("open:%d:%d:%d", id, mode, page)},
		},
	}}
}

func pushKB(h Homework) *models.InlineKeyboardMarkup {
	rows := [][]models.InlineKeyboardButton{
		{{Text: "Отметить выполненным", CallbackData: fmt.Sprintf("done:%d:0:0", h.ID)}},
	}
	if n := len(h.Attachments); n > 0 {
		rows = append(rows, []models.InlineKeyboardButton{
			{Text: fmt.Sprintf("Файлы (%d)", n), CallbackData: fmt.Sprintf("fl:%d", h.ID)},
		})
	}
	rows = append(rows, []models.InlineKeyboardButton{{Text: "К списку", CallbackData: "ls:0:0"}})
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}
