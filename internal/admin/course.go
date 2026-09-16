package admin

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

type lab struct {
	Code string
	Name string
}

var labCodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func NewCourseHandler(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !readRequest(w, r) {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("course_id"), 10, 64)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		c := course{ID: id}
		err = db.QueryRowContext(ctx, `SELECT code, display_name FROM courses WHERE id=$1`, id).Scan(&c.Code, &c.Name)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			log.Print("admin: cannot load course")
			http.Error(w, "Cannot load course", http.StatusInternalServerError)
			return
		}
		data := pageData{Course: &c}
		status := http.StatusOK
		if r.Method == http.MethodPost {
			data.Code = strings.TrimSpace(r.PostForm.Get("code"))
			data.Name = strings.TrimSpace(r.PostForm.Get("name"))
			if !labCodePattern.MatchString(data.Code) || !validText(data.Name, 200) {
				data.Error = "Код: от 1 до 64 латинских букв, цифр, дефисов или подчёркиваний. Название: от 1 до 200 символов."
				status = http.StatusBadRequest
			} else {
				_, err := db.ExecContext(ctx, `INSERT INTO labs(course_id, code, display_name) VALUES ($1,$2,$3)`, id, data.Code, data.Name)
				var pgErr *pq.Error
				switch {
				case err == nil:
					http.Redirect(w, r, "/admin/courses/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
					return
				case errors.As(err, &pgErr) && pgErr.Code == "23505":
					data.Error = "В этом курсе уже есть лабораторная с таким кодом."
					status = http.StatusConflict
				default:
					log.Print("admin: cannot create lab")
					data.Error = "Не удалось сохранить лабораторную. Попробуйте ещё раз."
					status = http.StatusInternalServerError
				}
			}
		}
		rows, err := db.QueryContext(ctx, `SELECT code, display_name FROM labs WHERE course_id=$1 ORDER BY code`, id)
		if err != nil {
			log.Print("admin: cannot load labs")
			http.Error(w, "Cannot load labs", http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var l lab
			if err := rows.Scan(&l.Code, &l.Name); err != nil {
				http.Error(w, "Cannot load labs", http.StatusInternalServerError)
				return
			}
			data.Labs = append(data.Labs, l)
		}
		if err := rows.Err(); err != nil {
			http.Error(w, "Cannot load labs", http.StatusInternalServerError)
			return
		}
		render(w, "course.html", status, data)
	})
}
