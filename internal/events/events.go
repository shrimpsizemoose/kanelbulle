package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrInvalidEvent = errors.New("event_type and _run_id must be nonempty strings of at most 128 characters without outer whitespace")

type Event struct {
	EventType string
	RunID     string
	// Original JSON, including custom fields.
	Document json.RawMessage
}

type Receipt struct {
	EventID    int64     `json:"event_id"`
	ReceivedAt time.Time `json:"received_at"`
}

func parse(body []byte) (Event, error) {
	var fields map[string]json.RawMessage
	if !utf8.Valid(body) || json.Unmarshal(body, &fields) != nil || fields == nil {
		return Event{}, ErrInvalidEvent
	}
	event := Event{Document: body}
	if json.Unmarshal(fields["event_type"], &event.EventType) != nil ||
		json.Unmarshal(fields["_run_id"], &event.RunID) != nil {
		return Event{}, ErrInvalidEvent
	}
	for _, value := range []string{event.EventType, event.RunID} {
		if value == "" || utf8.RuneCountInString(value) > 128 || strings.TrimSpace(value) != value || strings.ContainsRune(value, '\x00') {
			return Event{}, ErrInvalidEvent
		}
	}
	return event, nil
}

func appendEvent(ctx context.Context, db *sql.DB, courseID, enrollmentID, labID int64, event Event) (Receipt, error) {
	var receipt Receipt
	err := db.QueryRowContext(ctx, `INSERT INTO analytics_events
  (course_id,enrollment_id,lab_id,run_id,event_type,document)
  VALUES ($1,$2,$3,$4,$5,$6) RETURNING id,received_at`,
		courseID, enrollmentID, labID, event.RunID, event.EventType, string(event.Document)).Scan(&receipt.EventID, &receipt.ReceivedAt)
	receipt.ReceivedAt = receipt.ReceivedAt.UTC()
	return receipt, err
}

// Returns nil if the lab has no finish event.
func FirstFinish(ctx context.Context, db *sql.DB, enrollmentID, labID int64) (*Receipt, error) {
	var receipt Receipt
	err := db.QueryRowContext(ctx, `SELECT id,received_at FROM analytics_events
  WHERE enrollment_id=$1 AND lab_id=$2 AND event_type='100_lab_finish'
  ORDER BY received_at,id LIMIT 1`, enrollmentID, labID).Scan(&receipt.EventID, &receipt.ReceivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	receipt.ReceivedAt = receipt.ReceivedAt.UTC()
	return &receipt, nil
}
