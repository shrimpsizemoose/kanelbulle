package admin

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"html/template"
	"log"
	"net/http"
	"time"
)

//go:embed courses.html
var page string

var coursesTemplate = template.Must(template.New("courses").Parse(page))

type course struct {
	Code string
	Name string
}

func NewHandler(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		rows, err := db.QueryContext(ctx, `SELECT code, display_name FROM courses ORDER BY code`)
		if err != nil {
			log.Print("admin: cannot load courses")
			http.Error(w, "Cannot load courses", http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		var courses []course
		for rows.Next() {
			var c course
			if err := rows.Scan(&c.Code, &c.Name); err != nil {
				http.Error(w, "Cannot load courses", http.StatusInternalServerError)
				return
			}
			courses = append(courses, c)
		}
		if err := rows.Err(); err != nil {
			http.Error(w, "Cannot load courses", http.StatusInternalServerError)
			return
		}
		var body bytes.Buffer
		if err := coursesTemplate.Execute(&body, courses); err != nil {
			log.Print("admin: cannot render courses")
			http.Error(w, "Cannot render courses", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(body.Bytes())
	})
}
