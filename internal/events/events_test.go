package events

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	document := ` { "event_type":"custom.step", "_run_id":"run", "local_datetime":"not a timestamp", "n":9007199254740993, "nested":{"anything":true} } `
	event, err := parse([]byte(document))
	require.NoError(t, err)
	require.Equal(t, "custom.step", event.EventType)
	require.Equal(t, "run", event.RunID)
	require.Equal(t, document, string(event.Document))
	for _, body := range []string{
		"", "null", "[]", `"event"`, `{}`, `{"event_type":"start"}`, `{"_run_id":"run"}`,
		`{"event_type":null,"_run_id":"run"}`, `{"event_type":1,"_run_id":"run"}`,
		`{"event_type":"start","_run_id":false}`, `{"event_type":"start","_run_id":""}`,
		`{"event_type":" start","_run_id":"run"}`, `{"event_type":"start","_run_id":"run "}`,
		`{"event_type":"start","_run_id":"run"} {}`, `{"event_type":"start","_run_id":"run"} trailing`,
		`{"event_type":"start","_run_id":"bad\u0000run"}`,
		`{"event_type":"` + strings.Repeat("a", 129) + `","_run_id":"run"}`,
		`{"event_type":"start","_run_id":"` + strings.Repeat("x", 129) + `"}`,
		"{\"event_type\":\"bad\xff\",\"_run_id\":\"run\"}",
	} {
		_, err := parse([]byte(body))
		require.ErrorIs(t, err, ErrInvalidEvent)
	}
	// Length validation counts characters, not UTF-8 bytes.
	_, err = parse([]byte(`{"event_type":"` + strings.Repeat("я", 128) + `","_run_id":"run"}`))
	require.NoError(t, err)
}

func TestRejectBeforeDatabase(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle(Path, NewHandler(nil))
	for _, tc := range []struct {
		method, auth string
		status       int
	}{
		{"GET", "", 405}, {"POST", "", 401}, {"POST", "Bearer ", 401}, {"POST", "token-without-bearer", 401},
	} {
		req := httptest.NewRequest(tc.method, "/api/v2/courses/A/labs/01/events", strings.NewReader(`{}`))
		req.Header.Set("Authorization", tc.auth)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		require.Equal(t, tc.status, res.Code)
		require.Equal(t, "application/json", res.Header().Get("Content-Type"))
		if tc.status == 405 {
			require.Equal(t, "POST", res.Header().Get("Allow"))
		}
	}
}
