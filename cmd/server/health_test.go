package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHealthResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"success", nil, http.StatusOK, "ok\n"},
		{"database error", errors.New("private database details"), http.StatusServiceUnavailable, "unavailable\n"},
		{"timeout", context.DeadlineExceeded, http.StatusServiceUnavailable, "unavailable\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			handler := healthHandler(func(context.Context) error {
				calls++
				return tc.err
			})
			for i := 1; i <= 2; i++ {
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/healthz", nil))
				require.Equal(t, tc.status, res.Code)
				require.Equal(t, tc.body, res.Body.String())
				require.Equal(t, "text/plain; charset=utf-8", res.Header().Get("Content-Type"))
				require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
				require.Equal(t, i, calls)
			}
		})
	}
}

func TestHealthContext(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	var pingContext context.Context
	before := time.Now()
	handler := healthHandler(func(ctx context.Context) error {
		pingContext = ctx
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.False(t, deadline.Before(before.Add(time.Second)))
		require.False(t, deadline.After(time.Now().Add(time.Second)))
		require.NoError(t, ctx.Err())
		cancel()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		return ctx.Err()
	})
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/healthz", nil).WithContext(parent))
	require.NotNil(t, pingContext)
	require.Equal(t, http.StatusServiceUnavailable, res.Code)
}

func TestHealthCancelsContext(t *testing.T) {
	var pingContext context.Context
	handler := healthHandler(func(ctx context.Context) error {
		pingContext = ctx
		return nil
	})
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.NotNil(t, pingContext)
	require.ErrorIs(t, pingContext.Err(), context.Canceled)
}

func TestHealthRouting(t *testing.T) {
	calls := 0
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthHandler(func(context.Context) error {
		calls++
		return nil
	}))
	for _, tc := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodGet, "/healthz/", http.StatusNotFound},
	} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, tc.status, res.Code)
		require.Zero(t, calls)
	}
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.Equal(t, http.StatusOK, res.Code)
	require.Equal(t, 1, calls)
}
