package admin

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/lib/pq"
	"gopkg.in/yaml.v3"
)

type courseDocument struct {
	TokenPrefix string `yaml:"token_prefix"`
	Code        string `yaml:"code"`
	Name        string `yaml:"name"`
	Labs        []lab  `yaml:"labs"`
}

type yamlPanel struct {
	Text    string
	Version string
	Error   string
	Changes []string
	Ready   bool
}

func encodeCourse(c course, labs []lab) string {
	if labs == nil {
		labs = []lab{}
	}
	body, _ := yaml.Marshal(courseDocument{Code: c.Code, Name: c.Name, TokenPrefix: c.TokenPrefix, Labs: labs})
	return string(body)
}

func documentVersion(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

func parseCourse(text string) (courseDocument, error) {
	var doc courseDocument
	decoder := yaml.NewDecoder(strings.NewReader(text))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil {
		return doc, fmt.Errorf("Некорректный YAML: %v", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return doc, errors.New("Нужен ровно один YAML-документ.")
	}
	if !codePattern.MatchString(doc.Code) || !validText(doc.Name, 200) || strings.TrimSpace(doc.Name) != doc.Name {
		return doc, errors.New("Проверьте код и название курса: код — 1–64 латинских буквы, цифры, дефисы или подчёркивания; название — 1–200 символов без пробелов по краям.")
	}
	if !tokenPrefixPattern.MatchString(doc.TokenPrefix) {
		return doc, errors.New("token_prefix: 2–32 латинских буквы, цифры или дефисы; начинается с буквы или цифры, заканчивается дефисом.")
	}
	seen := map[string]bool{}
	seenIDs := map[int64]bool{}
	for _, l := range doc.Labs {
		if l.ID < 0 || (l.ID != 0 && seenIDs[l.ID]) {
			return doc, fmt.Errorf("Некорректный или повторяющийся ID лабораторной: %d.", l.ID)
		}
		if l.ID != 0 {
			seenIDs[l.ID] = true
		}
		if !codePattern.MatchString(l.Code) || !validText(l.Name, 200) || strings.TrimSpace(l.Name) != l.Name {
			return doc, fmt.Errorf("Некорректный код или название лабораторной %q.", l.Code)
		}
		if seen[l.Code] {
			return doc, fmt.Errorf("Код лабораторной %q повторяется.", l.Code)
		}
		seen[l.Code] = true
	}
	sort.Slice(doc.Labs, func(i, j int) bool { return doc.Labs[i].Code < doc.Labs[j].Code })
	return doc, nil
}

func previewCourse(c course, labs []lab, doc courseDocument) []string {
	changes := []string{}
	if c.Code != doc.Code {
		changes = append(changes, fmt.Sprintf("Код курса: %s → %s", c.Code, doc.Code))
	}
	if c.Name != doc.Name {
		changes = append(changes, fmt.Sprintf("Название курса: %s → %s", c.Name, doc.Name))
	}
	if c.TokenPrefix != doc.TokenPrefix {
		changes = append(changes, fmt.Sprintf("Префикс новых токенов: %s → %s (выданные токены сохранятся)", c.TokenPrefix, doc.TokenPrefix))
	}
	existing := map[int64]lab{}
	for _, l := range labs {
		existing[l.ID] = l
	}
	for _, l := range doc.Labs {
		old, found := existing[l.ID]
		if !found {
			changes = append(changes, fmt.Sprintf("Добавить %s: %s", l.Code, l.Name))
		} else {
			if old.Code != l.Code {
				changes = append(changes, fmt.Sprintf("Код лабораторной #%d: %s → %s", l.ID, old.Code, l.Code))
			}
			if old.Name != l.Name {
				changes = append(changes, fmt.Sprintf("Название %s: %s → %s", l.Code, old.Name, l.Name))
			}
		}
		delete(existing, l.ID)
	}
	if len(existing) > 0 {
		changes = append(changes, fmt.Sprintf("Оставить без изменений лабораторные вне YAML: %d.", len(existing)))
	}
	if len(changes) == 0 {
		changes = append(changes, "Изменений нет.")
	}
	return changes
}

var errStaleCourse = errors.New("course changed since preview")

func applyCourse(ctx context.Context, db *sql.DB, id int64, version string, doc courseDocument) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	c := course{ID: id}
	if err = tx.QueryRowContext(ctx, `SELECT code,display_name,token_prefix FROM courses WHERE id=$1 FOR UPDATE`, id).Scan(&c.Code, &c.Name, &c.TokenPrefix); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,code,display_name FROM labs WHERE course_id=$1 ORDER BY code`, id)
	if err != nil {
		return err
	}
	labs, err := scanLabs(rows)
	if err != nil {
		return err
	}
	if documentVersion(encodeCourse(c, labs)) != version {
		return errStaleCourse
	}
	if err = validateLabEdits(labs, doc.Labs); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE courses SET code=$1,display_name=$2,token_prefix=$3 WHERE id=$4`, doc.Code, doc.Name, doc.TokenPrefix, id); err != nil {
		return err
	}
	for _, l := range doc.Labs {
		if l.ID == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO labs(course_id,code,display_name) VALUES ($1,$2,$3)`, id, l.Code, l.Name)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE labs SET code=$1,display_name=$2 WHERE id=$3 AND course_id=$4`, l.Code, l.Name, l.ID, id)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func editYAML(w http.ResponseWriter, r *http.Request, db *sql.DB, data *pageData) bool {
	data.YAML.Text = r.PostForm.Get("yaml")
	data.YAML.Version = r.PostForm.Get("version")
	if r.PostForm.Get("action") == "yaml-edit" {
		return false
	}
	doc, err := parseCourse(data.YAML.Text)
	if err != nil {
		data.YAML.Error = err.Error()
		return false
	}
	if r.PostForm.Get("action") == "yaml-apply" {
		err = applyCourse(r.Context(), db, data.Course.ID, data.YAML.Version, doc)
		if err == nil {
			http.Redirect(w, r, "/admin/courses/"+doc.Code, http.StatusSeeOther)
			return true
		}
		var pgErr *pq.Error
		switch {
		case errors.Is(err, errStaleCourse):
			data.YAML.Error = "Курс изменился после предпросмотра. Нажмите «Проверить» ещё раз."
		case errors.As(err, &pgErr) && pgErr.Code == "23505":
			data.YAML.Error = "Курс с таким кодом уже существует."
		default:
			data.YAML.Error = "Не удалось сохранить изменения. Ничего не применено."
		}
		return false
	}
	if err := validateLabEdits(data.Labs, doc.Labs); err != nil {
		data.YAML.Error = err.Error()
		return false
	}
	data.YAML.Version = documentVersion(encodeCourse(*data.Course, data.Labs))
	data.YAML.Changes = previewCourse(*data.Course, data.Labs, doc)
	data.YAML.Ready = true
	return false
}

func validateLabEdits(existing, edited []lab) error {
	byID := map[int64]lab{}
	byCode := map[string]int64{}
	for _, l := range existing {
		byID[l.ID] = l
		byCode[l.Code] = l.ID
	}
	for _, l := range edited {
		if l.ID != 0 {
			if _, ok := byID[l.ID]; !ok {
				return fmt.Errorf("Лабораторная #%d не принадлежит этому курсу или уже удалена.", l.ID)
			}
		}
		if owner, found := byCode[l.Code]; found && owner != l.ID {
			return fmt.Errorf("Код %s уже занят лабораторной #%d. Для редактирования сохраните её ID.", l.Code, owner)
		}
	}
	return nil
}
