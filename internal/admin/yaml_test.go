package admin

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseCourse(t *testing.T) {
	for _, text := range []string{
		"code: bad/code\nname: Course",
		"code: bad code\nname: Course",
		"code: Хорошо\nname: Course",
		"code: DE26\nname: Course\nunknown: yes",
		"code: DE26\ncode: DE27\nname: Course",
		"code: DE26\nname: Course\n---\ncode: OTHER\nname: Other",
		"code: DE26\nname: Course\nlabs:\n - {code: one, name: One}\n - {code: one, name: Duplicate}",
		"code: DE26\nname: Course\nlabs:\n - {code: one, name: One, extra: nope}",
		"code: DE26\nname: ' Course '",
		"code: DE26\nname: Course\nlabs:\n - {id: -1, code: one, name: One}",
		"code: DE26\nname: Course\nlabs:\n - {id: 7, code: one, name: One}\n - {id: 7, code: two, name: Two}",
		"code: DE26\nname: Course\nlabs:\n - {id: 7, code: one, name: One, delete: true}",
	} {
		_, err := parseCourse("token_prefix: knb2-\n" + text)
		require.Error(t, err, text)
	}
	c := course{Code: "DE26", Name: "Курс", TokenPrefix: "npl-rt1-"}
	labs := []lab{{ID: 7, Code: "01", Name: "Введение"}}
	text := encodeCourse(c, labs)
	doc, err := parseCourse(text)
	require.NoError(t, err)
	require.Equal(t, c.Code, doc.Code)
	require.Equal(t, c.TokenPrefix, doc.TokenPrefix)
	require.Equal(t, labs, doc.Labs)
}

func TestTokenPrefixValidation(t *testing.T) {
	for _, prefix := range []string{"", "bad_", "no-dash", "-", "-start-", "кириллица-", " leading-", "line-\n", "abcdefghijklmnopqrstuvwxyz123456-"} {
		_, err := parseCourse("code: A\nname: Course\ntoken_prefix: " + strconv.Quote(prefix))
		require.Error(t, err, prefix)
	}
	for _, prefix := range []string{"a-", "npl-rt1-", "NPL-", "abcdefghijklmnopqrstuvwxyz12345-"} {
		_, err := parseCourse("code: A\nname: Course\ntoken_prefix: " + prefix)
		require.NoError(t, err, prefix)
	}
}
