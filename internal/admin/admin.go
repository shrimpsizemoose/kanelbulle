package admin

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

//go:embed *.html static/*
var pages embed.FS

var templates = template.Must(template.ParseFS(pages, "*.html"))

var codePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var tokenPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,30}-$`)

type course struct {
	TokenPrefix string
	ID          int64
	Code        string
	Name        string
}

type pageData struct {
	TokenPrefix string
	HasEvents   bool
	YAML        yamlPanel
	Lab         *lab
	Course      *course
	Labs        []lab
	Courses     []course
	Code        string
	Name        string
	Error       string
}

func NewHandler(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !readRequest(w, r) {
			return
		}
		data := pageData{TokenPrefix: "knb2-"}
		status := http.StatusOK
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if r.Method == http.MethodPost {
			data.Code = strings.TrimSpace(r.PostForm.Get("code"))
			data.Name = strings.TrimSpace(r.PostForm.Get("name"))
			data.TokenPrefix = r.PostForm.Get("token_prefix")
			if !codePattern.MatchString(data.Code) || !validText(data.Name, 200) || !tokenPrefixPattern.MatchString(data.TokenPrefix) {
				data.Error = "Код: 1–64 латинских буквы, цифры, дефисы или подчёркивания. Название: 1–200 символов. Префикс: 2–32 латинских буквы, цифры или дефисы; начинается с буквы или цифры, заканчивается дефисом."
				status = http.StatusBadRequest
			} else {
				_, err := db.ExecContext(ctx, `INSERT INTO courses(code, display_name, token_prefix) VALUES ($1,$2,$3)`, data.Code, data.Name, data.TokenPrefix)
				var pgErr *pq.Error
				switch {
				case err == nil:
					http.Redirect(w, r, "/admin", http.StatusSeeOther)
					return
				case errors.As(err, &pgErr) && pgErr.Code == "23505":
					data.Error = "Курс с таким кодом уже существует."
					status = http.StatusConflict
				default:
					log.Print("admin: cannot create course")
					data.Error = "Не удалось сохранить курс. Попробуйте ещё раз."
					status = http.StatusInternalServerError
				}
			}
		}
		rows, err := db.QueryContext(ctx, `SELECT id, code, display_name, token_prefix FROM courses ORDER BY code`)
		if err != nil {
			log.Print("admin: cannot load courses")
			http.Error(w, "Cannot load courses", http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		for rows.Next() {
			var c course
			if err := rows.Scan(&c.ID, &c.Code, &c.Name, &c.TokenPrefix); err != nil {
				http.Error(w, "Cannot load courses", http.StatusInternalServerError)
				return
			}
			data.Courses = append(data.Courses, c)
		}
		if err := rows.Err(); err != nil {
			http.Error(w, "Cannot load courses", http.StatusInternalServerError)
			return
		}
		render(w, "courses.html", status, data)
	})
}

func validText(value string, limit int) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit && !strings.ContainsRune(value, '\x00')
}

func render(w http.ResponseWriter, name string, status int, data pageData) {
	var body bytes.Buffer
	if err := templates.ExecuteTemplate(&body, name, data); err != nil {
		log.Print("admin: cannot render courses")
		http.Error(w, "Cannot render courses", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

func readRequest(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	if r.Method == http.MethodPost {
		origin, err := url.Parse(r.Header.Get("Origin"))
		if err != nil || origin.Host != r.Host || (origin.Scheme != "http" && origin.Scheme != "https") || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Forbidden origin", http.StatusForbidden)
			return false
		}
		r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return false
		}
	}
	return true
}

func Static() http.Handler {
	return http.FileServer(http.FS(pages))
}
