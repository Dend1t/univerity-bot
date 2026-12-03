package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Role string

const (
	RoleNone    Role = ""
	RoleTeacher Role = "teacher"
	RoleHeadman Role = "headman"
	RoleStudent Role = "student"
)

func (r Role) Title() string {
	switch r {
	case RoleTeacher:
		return "Преподаватель"
	case RoleHeadman:
		return "Староста"
	case RoleStudent:
		return "Студент"
	}
	return "Гость"
}

type Program struct{ Code, Title string }

var programs = []Program{
	{"ISIT", "ИСИТ"},
	{"PI", "ПИ"},
	{"KB", "КБ"},
	{"IB", "ИБ"},
	{"MKN", "МКН"},
	{"PRINF", "ПРИНФ"},
}

var programAlias = func() map[string]string {
	m := make(map[string]string, len(programs)*2)
	for _, p := range programs {
		m[p.Code] = p.Code
		m[p.Title] = p.Code
	}
	return m
}()

func normalizeProgram(s string) (string, bool) {
	k := strings.ToUpper(strings.TrimSpace(s))
	k = strings.NewReplacer(" ", "", "-", "", "_", "").Replace(k)
	c, ok := programAlias[k]
	return c, ok
}

func programTitle(code string) string {
	for _, p := range programs {
		if p.Code == code {
			return p.Title
		}
	}
	return code
}

func programsByLen() []Program {
	out := append([]Program(nil), programs...)
	sort.Slice(out, func(i, j int) bool { return len(out[i].Code) > len(out[j].Code) })
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func canonGroup(code, digits string) string { return code + "-" + digits }

func normalizeGroup(code, raw string) string {
	if code == "" {
		return ""
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, raw)
	if len(digits) != 3 || digits[0] == '0' {
		return ""
	}
	if digits[1] < '1' || digits[1] > '6' {
		return ""
	}
	return canonGroup(code, digits)
}

func CourseOfGroup(g string) int {
	i := strings.LastIndexByte(g, '-')
	if i < 0 || len(g)-i != 4 {
		return 0
	}
	return int(g[i+2] - '0')
}

func prettyGroup(g string) string {
	for _, p := range programs {
		if strings.HasPrefix(g, p.Code+"-") {
			return p.Title + "-" + strings.TrimPrefix(g, p.Code+"-")
		}
	}
	return g
}

type Teacher struct{ ID, Name, Subject string }

func (t Teacher) Password() string { return "FCS" + t.ID }

var teachers = []Teacher{
	{"00001", "Преподаватель_тест_1", "Математический анализ"},
	{"00002", "Преподаватель_тест_2", "Основы программирования"},
	{"00003", "Преподаватель_тест_3", "Дискретная математика"},
	{"00004", "Преподаватель_тест_4", "Оптика и механика"},
	{"00005", "Преподаватель_тест_5", "История"},
}

var teacherByPassword = func() map[string]Teacher {
	m := make(map[string]Teacher, len(teachers))
	for _, t := range teachers {
		m[t.Password()] = t
	}
	return m
}()

func teacherByID(id string) (Teacher, bool) {
	for _, t := range teachers {
		if t.ID == id {
			return t, true
		}
	}
	return Teacher{}, false
}

func subjects() []string {
	out := make([]string, 0, len(teachers))
	for _, t := range teachers {
		out = append(out, t.Subject)
	}
	return out
}

type HeadmanPass struct {
	Program string
	Course  int
	Group   string
	Deputy  bool
}

func parseHeadmanPassword(raw string) (HeadmanPass, bool) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.NewReplacer(" ", "", "-", "", "_", "").Replace(s)
	for _, p := range programsByLen() {
		for _, pref := range []string{p.Code, p.Title} {
			if !strings.HasPrefix(s, pref) {
				continue
			}
			rest := s[len(pref):]
			if len(rest) != 4 || !isDigits(rest) || rest[0] == '0' {
				return HeadmanPass{}, false
			}
			course := int(rest[1] - '0')
			if course < 1 || course > 6 {
				return HeadmanPass{}, false
			}
			if rest[2] != '1' && rest[2] != '2' {
				return HeadmanPass{}, false
			}
			if rest[3] != '1' && rest[3] != '2' {
				return HeadmanPass{}, false
			}
			return HeadmanPass{
				Program: p.Code,
				Course:  course,
				Group:   canonGroup(p.Code, rest[:3]),
				Deputy:  rest[3] == '2',
			}, true
		}
	}
	return HeadmanPass{}, false
}

type Student struct {
	Faculty string `json:"faculty"`
	Program string `json:"program"`
	Course  int    `json:"course"`
	Group   string `json:"group"`
}

func (s Student) String() string {
	return fmt.Sprintf("%s · %s · %d курс · %s",
		s.Faculty, programTitle(s.Program), s.Course, prettyGroup(s.Group))
}

type User struct {
	ChatID    int64   `json:"chat_id"`
	Role      Role    `json:"role"`
	Deputy    bool    `json:"deputy,omitempty"`
	TeacherID string  `json:"teacher_id,omitempty"`
	Student   Student `json:"student,omitempty"`
	Done      []int   `json:"done,omitempty"`
	Blocked   bool    `json:"blocked,omitempty"`
}

func (u User) CanPublish() bool { return u.Role == RoleTeacher || u.Role == RoleHeadman }
func (u User) IsLearner() bool  { return u.Role == RoleStudent || u.Role == RoleHeadman }

type Attachment struct {
	FileID string `json:"file_id"`
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
}

type Homework struct {
	ID           int          `json:"id"`
	TeacherID    string       `json:"teacher_id,omitempty"`
	AuthorChatID int64        `json:"author_chat_id,omitempty"`
	Subject      string       `json:"subject"`
	Text         string       `json:"text"`
	Faculty      string       `json:"faculty,omitempty"`
	Program      string       `json:"program,omitempty"`
	Course       int          `json:"course,omitempty"`
	Group        string       `json:"group,omitempty"`
	DueAt        time.Time    `json:"due_at,omitempty"`
	Attachments  []Attachment `json:"attachments,omitempty"`
	Reminded24   bool         `json:"reminded_24,omitempty"`
	Reminded2h   bool         `json:"reminded_2h,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

func (h Homework) Audience() string {
	var p []string
	if h.Faculty != "" {
		p = append(p, h.Faculty)
	}
	if h.Program != "" {
		p = append(p, programTitle(h.Program))
	}
	if h.Course != 0 {
		p = append(p, fmt.Sprintf("%d курс", h.Course))
	}
	switch {
	case h.Group != "":
		p = append(p, prettyGroup(h.Group))
	case h.Course != 0:
		p = append(p, "все группы")
	case h.Program != "":
		p = append(p, "все курсы")
	case h.Faculty != "":
		p = append(p, "все направления")
	default:
		return "все студенты"
	}
	return strings.Join(p, " · ")
}

func (h Homework) Matches(s Student) bool {
	if h.Faculty != "" && !strings.EqualFold(h.Faculty, s.Faculty) {
		return false
	}
	if h.Program != "" && !strings.EqualFold(h.Program, s.Program) {
		return false
	}
	if h.Course != 0 && h.Course != s.Course {
		return false
	}
	if h.Group != "" && !strings.EqualFold(h.Group, s.Group) {
		return false
	}
	return true
}

func CanManage(u User, h Homework) bool {
	if !u.CanPublish() {
		return false
	}
	if h.AuthorChatID != 0 {
		return h.AuthorChatID == u.ChatID
	}
	return u.Role == RoleTeacher && h.TeacherID == u.TeacherID
}

func hasID(ids []int, id int) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

func removeID(ids []int, id int) []int {
	for i, v := range ids {
		if v == id {
			return append(ids[:i], ids[i+1:]...)
		}
	}
	return ids
}

var (
	plusRe = regexp.MustCompile(`^\+\s*(\d{1,2})\s*[дd]?$`)
	dateRe = regexp.MustCompile(`^(\d{1,2})\.(\d{1,2})(?:\.(\d{4}))?(?:\s+(\d{1,2}):(\d{2}))?$`)
)

func parseDue(raw string, now time.Time, loc *time.Location) (time.Time, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return time.Time{}, false
	}
	now = now.In(loc)
	eod := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 0, 0, loc)
	}
	switch s {
	case "сегодня":
		return eod(now), true
	case "завтра":
		return eod(now.AddDate(0, 0, 1)), true
	case "послезавтра":
		return eod(now.AddDate(0, 0, 2)), true
	}
	if m := plusRe.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n < 1 || n > 60 {
			return time.Time{}, false
		}
		return eod(now.AddDate(0, 0, n)), true
	}
	m := dateRe.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	day, _ := strconv.Atoi(m[1])
	mon, _ := strconv.Atoi(m[2])
	year := now.Year()
	if m[3] != "" {
		year, _ = strconv.Atoi(m[3])
	}
	hh, mm := 23, 59
	if m[4] != "" {
		hh, _ = strconv.Atoi(m[4])
		mm, _ = strconv.Atoi(m[5])
	}
	if mon < 1 || mon > 12 || day < 1 || day > 31 || hh > 23 || mm > 59 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(mon), day, hh, mm, 0, 0, loc)
	if t.Day() != day || int(t.Month()) != mon {
		return time.Time{}, false
	}
	if !t.After(now) {
		if m[3] == "" && m[4] == "" {
			t = t.AddDate(1, 0, 0)
		} else {
			return time.Time{}, false
		}
	}
	return t, true
}

const schemaVersion = 2

type Store struct {
	mu            sync.RWMutex
	path          string
	SchemaVersion int               `json:"schema_version"`
	Users         map[int64]*User   `json:"users"`
	HW            map[int]*Homework `json:"hw"`
	NextID        int               `json:"next_id"`
}

func LoadStore(path string) *Store {
	s := &Store{path: path, SchemaVersion: schemaVersion,
		Users: map[int64]*User{}, HW: map[int]*Homework{}, NextID: 1}
	if path == "" {
		log.Println("хранилище: только память")
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("хранилище: %v", err)
		}
		return s
	}
	if err := json.Unmarshal(data, s); err != nil {
		log.Printf("хранилище повреждено (%v) — стартуем с чистого", err)
		return s
	}
	if s.Users == nil {
		s.Users = map[int64]*User{}
	}
	if s.HW == nil {
		s.HW = map[int]*Homework{}
	}
	if s.NextID == 0 {
		s.NextID = 1
	}
	s.migrate()
	s.SchemaVersion = schemaVersion
	log.Printf("хранилище: %d пользователей, %d заданий", len(s.Users), len(s.HW))
	return s
}

func (s *Store) migrate() {
	for _, u := range s.Users {
		if code, ok := normalizeProgram(u.Student.Program); ok {
			u.Student.Program = code
		} else {
			u.Student.Program = ""
		}
		if u.Student.Program != "" {
			u.Student.Group = normalizeGroup(u.Student.Program, u.Student.Group)
		}
		var alive []int
		for _, id := range u.Done {
			if _, ok := s.HW[id]; ok {
				alive = append(alive, id)
			}
		}
		u.Done = alive
	}
	for _, h := range s.HW {
		if code, ok := normalizeProgram(h.Program); ok {
			h.Program = code
		} else {
			h.Program = ""
		}
		if h.Program != "" && h.Group != "" {
			h.Group = normalizeGroup(h.Program, h.Group)
		}
	}
}

func (s *Store) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.Marshal(s)
	if err != nil {
		log.Printf("сериализация: %v", err)
		return
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("запись: %v", err)
		return
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		log.Printf("запись: %v", err)
		return
	}
	if err = f.Sync(); err != nil {
		f.Close()
		log.Printf("fsync: %v", err)
		return
	}
	if err = f.Close(); err != nil {
		log.Printf("close: %v", err)
		return
	}
	if err = os.Rename(tmp, s.path); err != nil {
		log.Printf("rename: %v", err)
	}
}

func (s *Store) User(chatID int64) User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if u, ok := s.Users[chatID]; ok {
		return *u
	}
	return User{ChatID: chatID}
}

func (s *Store) PutUser(u User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := u
	s.Users[u.ChatID] = &cp
	s.saveLocked()
}

func (s *Store) DropUser(chatID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.Users, chatID)
	s.saveLocked()
}

func (s *Store) MarkBlocked(chatID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.Users[chatID]; ok && !u.Blocked {
		u.Blocked = true
		s.saveLocked()
	}
}

func (s *Store) AddHW(h Homework) Homework {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	h.ID, s.NextID = s.NextID, s.NextID+1
	h.CreatedAt, h.UpdatedAt = now, now
	s.HW[h.ID] = &h
	s.saveLocked()
	return h
}

func (s *Store) EditTextBy(u User, id int, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.HW[id]
	if !ok {
		return errors.New("задание уже удалено")
	}
	if !CanManage(u, *h) {
		return errors.New("нет прав на изменение")
	}
	h.Text, h.UpdatedAt = text, time.Now()
	s.saveLocked()
	return nil
}

func (s *Store) DeleteHWBy(u User, id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.HW[id]
	if !ok {
		return errors.New("задание уже удалено")
	}
	if !CanManage(u, *h) {
		return errors.New("нет прав на удаление")
	}
	delete(s.HW, id)
	for _, usr := range s.Users {
		usr.Done = removeID(usr.Done, id)
	}
	s.saveLocked()
	return nil
}

func (s *Store) HWByID(id int) (Homework, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.HW[id]
	if !ok {
		return Homework{}, false
	}
	return *h, true
}

func sortHW(out []Homework) []Homework {
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

func (s *Store) HWOfAuthor(chatID int64) []Homework {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Homework
	for _, h := range s.HW {
		if h.AuthorChatID == chatID {
			out = append(out, *h)
		}
	}
	return sortHW(out)
}

func (s *Store) HWOfTeacher(teacherID string) []Homework {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Homework
	for _, h := range s.HW {
		if h.TeacherID == teacherID {
			out = append(out, *h)
		}
	}
	return sortHW(out)
}

func (s *Store) HWForStudent(st Student) []Homework {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Homework
	for _, h := range s.HW {
		if h.Matches(st) {
			out = append(out, *h)
		}
	}
	return sortHW(out)
}

func (s *Store) ToggleDone(chatID int64, hwID int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.Users[chatID]
	if !ok {
		return false, errors.New("сначала зарегистрируйся: /start")
	}
	if !u.IsLearner() {
		return false, errors.New("отмечать сдачу могут только студенты")
	}
	h, ok := s.HW[hwID]
	if !ok {
		return false, errors.New("задание удалено")
	}
	if !h.Matches(u.Student) {
		return false, errors.New("задание не для твоей группы")
	}
	if hasID(u.Done, hwID) {
		u.Done = removeID(u.Done, hwID)
		s.saveLocked()
		return false, nil
	}
	u.Done = append(u.Done, hwID)
	s.saveLocked()
	return true, nil
}

func (s *Store) DoneStats(h Homework) (int, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	done, total := 0, 0
	for _, u := range s.Users {
		if !u.IsLearner() || !h.Matches(u.Student) {
			continue
		}
		total++
		if hasID(u.Done, h.ID) {
			done++
		}
	}
	return done, total
}

func (s *Store) Audience(h Homework, exclude int64) []int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []int64
	for id, u := range s.Users {
		if id == exclude || u.Blocked || !u.IsLearner() || !h.Matches(u.Student) {
			continue
		}
		out = append(out, id)
	}
	return out
}

type ReminderJob struct {
	ChatID int64
	HW     Homework
	Kind   string
}

func (s *Store) ClaimReminders(now time.Time) []ReminderJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	var jobs []ReminderJob
	changed := false
	for _, h := range s.HW {
		if h.DueAt.IsZero() || !now.Before(h.DueAt) {
			continue
		}
		left := h.DueAt.Sub(now)
		kind := ""
		switch {
		case left <= 2*time.Hour && !h.Reminded2h:
			kind, h.Reminded2h, h.Reminded24 = "2h", true, true
		case left <= 24*time.Hour && !h.Reminded24:
			kind, h.Reminded24 = "24h", true
		default:
			continue
		}
		changed = true
		for _, u := range s.Users {
			if u.Blocked || !u.IsLearner() || !h.Matches(u.Student) || hasID(u.Done, h.ID) {
				continue
			}
			jobs = append(jobs, ReminderJob{ChatID: u.ChatID, HW: *h, Kind: kind})
		}
	}
	if changed {
		s.saveLocked()
	}
	return jobs
}

const (
	stepNone        = ""
	stepTeacherPass = "teacher_pass"
	stepHeadmanPass = "headman_pass"
	stepFaculty     = "stu_faculty"
	stepProgram     = "stu_program"
	stepCourse      = "stu_course"
	stepGroup       = "stu_group"
	stepHWFac       = "hw_faculty"
	stepHWProgram   = "hw_program"
	stepHWCourse    = "hw_course"
	stepHWGroup     = "hw_group"
	stepHWText      = "hw_text"
	stepHWDue       = "hw_due"
	stepHWFiles     = "hw_files"
	stepHWEdit      = "hw_edit"
)

const sessionTTL = 30 * time.Minute

type Session struct {
	Step  string
	HWID  int
	Draft Homework
	Reg   Student
	Fix   bool
}

type sessionEntry struct {
	s  Session
	at time.Time
}

type Sessions struct {
	mu sync.Mutex
	m  map[int64]sessionEntry
}

func NewSessions() *Sessions { return &Sessions{m: map[int64]sessionEntry{}} }

func (s *Sessions) Get(id int64) Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok {
		return Session{}
	}
	if time.Since(e.at) > sessionTTL {
		delete(s.m, id)
		return Session{}
	}
	return e.s
}

func (s *Sessions) Set(id int64, v Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = sessionEntry{s: v, at: time.Now()}
}

func (s *Sessions) Clear(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

func (s *Sessions) GCLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.mu.Lock()
			for id, e := range s.m {
				if time.Since(e.at) > sessionTTL {
					delete(s.m, id)
				}
			}
			s.mu.Unlock()
		}
	}
}
