package tokens

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestValidation(t *testing.T) {
	handler, err := NewHandler(nil, "service-secret")
	require.NoError(t, err)
	valid := `{"course_code":"A","student_id":"ivan.ivanov","telegram_id":123}`
	for _, tc := range []struct {
		name, method, auth, contentType, body string
		status                                int
		code                                  string
	}{
		{"method", "GET", "", "", "", 405, "method_not_allowed"},
		{"missing auth", "POST", "", "application/json", valid, 401, "unauthorized"},
		{"student token", "POST", "Bearer knb2_student", "application/json", valid, 401, "unauthorized"},
		{"wrong scheme", "POST", "service-secret", "application/json", valid, 401, "unauthorized"},
		{"missing media type", "POST", "Bearer service-secret", "", valid, 415, "unsupported_media_type"},
		{"text body", "POST", "Bearer service-secret", "text/plain", valid, 415, "unsupported_media_type"},
		{"empty", "POST", "Bearer service-secret", "application/json", "", 400, "invalid_request"},
		{"null", "POST", "Bearer service-secret", "application/json", "null", 400, "invalid_request"},
		{"array", "POST", "Bearer service-secret", "application/json", "[]", 400, "invalid_request"},
		{"trailing", "POST", "Bearer service-secret", "application/json", valid + "{}", 400, "invalid_request"},
		{"unknown field", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","student_id":"ivan","telegram_id":123,"telegram_username":"ivan"}`, 400, "invalid_request"},
		{"numeric course ID", "POST", "Bearer service-secret", "application/json", `{"course_id":1,"student_id":"ivan","telegram_id":123}`, 400, "invalid_request"},
		{"ID alongside code", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","course_id":1,"student_id":"ivan","telegram_id":123}`, 400, "invalid_request"},
		{"numeric course code", "POST", "Bearer service-secret", "application/json", `{"course_code":1,"student_id":"ivan","telegram_id":123}`, 400, "invalid_request"},
		{"invalid course code", "POST", "Bearer service-secret", "application/json", `{"course_code":"A B","student_id":"ivan","telegram_id":123}`, 400, "invalid_request"},
		{"slash course code", "POST", "Bearer service-secret", "application/json", `{"course_code":"A/B","student_id":"ivan","telegram_id":123}`, 400, "invalid_request"},
		{"long course code", "POST", "Bearer service-secret", "application/json", `{"course_code":"` + strings.Repeat("A", 65) + `","student_id":"ivan","telegram_id":123}`, 400, "invalid_request"},
		{"missing ID", "POST", "Bearer service-secret", "application/json", `{"course_code":"A"}`, 400, "invalid_request"},
		{"negative ID", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":-1}`, 400, "invalid_request"},
		{"fractional ID", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":1.5}`, 400, "invalid_request"},
		{"overflow", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":9223372036854775808}`, 400, "invalid_request"},
		{"missing student", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":123}`, 400, "invalid_request"},
		{"empty student", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":123,"student_id":""}`, 400, "invalid_request"},
		{"whitespace student", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":123,"student_id":" ivan "}`, 400, "invalid_request"},
		{"NUL student", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":123,"student_id":"iv\u0000an"}`, 400, "invalid_request"},
		{"long student", "POST", "Bearer service-secret", "application/json", `{"course_code":"A","telegram_id":123,"student_id":"` + strings.Repeat("я", 129) + `"}`, 400, "invalid_request"},
		{"oversized", "POST", "Bearer service-secret", "application/json", valid + strings.Repeat(" ", 4096), 413, "request_too_large"},
	} {
		for _, path := range []string{Path, RotatePath} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", tc.auth)
				req.Header.Set("Content-Type", tc.contentType)
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				require.Equal(t, tc.status, res.Code)
				require.Contains(t, res.Body.String(), `"code":"`+tc.code+`"`)
				require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
				require.Equal(t, "application/json", res.Header().Get("Content-Type"))
				require.NotContains(t, res.Body.String(), "service-secret")
				require.NotContains(t, res.Body.String(), "knb2_student")
				if tc.status == http.StatusMethodNotAllowed {
					require.Equal(t, "POST", res.Header().Get("Allow"))
				}
			})
		}
	}
}

func TestEmptyServiceCredential(t *testing.T) {
	for _, secret := range []string{"", "   "} {
		_, err := NewHandler(nil, secret)
		require.Error(t, err)
	}
}
