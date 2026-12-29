package serviceauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"
)

func NewBearer(token string) (func(string) bool, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("service token is required")
	}
	expected := sha256.Sum256([]byte("Bearer " + token))
	return func(authorization string) bool {
		supplied := sha256.Sum256([]byte(authorization))
		return subtle.ConstantTimeCompare(expected[:], supplied[:]) == 1
	}, nil
}
