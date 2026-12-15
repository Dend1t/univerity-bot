<div align="center">
  <h1>🤖 Univerity Bot</h1>
  <p><b>Telegram-бот для управления домашними заданиями и учебным процессом (прототип Дневник.ру)</b></p>

  <p>
    <img src="https://img.shields.io/badge/Go-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go">
    <img src="https://img.shields.io/badge/Telegram-Bot-2CA5E0?style=flat-square&logo=telegram&logoColor=white" alt="Telegram">
    <img src="https://img.shields.io/github/last-commit/Dend1t/univerity-bot?style=flat-square" alt="Last Commit">
    <img src="https://img.shields.io/github/repo-size/Dend1t/univerity-bot?style=flat-square" alt="Repo Size">
  </p>
</div>

---

## 📖 О проекте

**Univerity Bot** — это Telegram-бот, являющийся частью экосистемы [Univerity](https://github.com/Dend1t/univerity). Бот позволяет студентам и преподавателям удобно отслеживать домашние задания и взаимодействовать с учебным дневником прямо в мессенджере.

---

## 🛠 Стек технологий

* **Язык:** Go (Golang)
* **Telegram Bot API:** [`github.com/go-telegram/bot`](https://github.com/go-telegram/bot)

---

## 📂 Структура проекта

```text
univerity-bot/
├── main.go       # Точка входа, настройка и запуск бота
├── handlers.go   # Обработчики команд, кнопок и сообщений
├── store.go      # Логика хранения и управления данными
├── widget.go     # Виджеты и форматирование сообщений/интерфейса
├── go.mod        # Описание модуля и зависимостей
└── go.sum        # Контрольные суммы зависимостей
