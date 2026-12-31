package matrix

import (
	"errors"
	"maunium.net/go/mautrix"
	"net/http"
	"strings"
	"testing"
)

func TestErrorsDoNotExposeResponses(t *testing.T) {
	err := mautrix.HTTPError{Response: &http.Response{StatusCode: 403}, ResponseBody: "secret-value", Message: "secret-value"}
	result := safe("update role", err).Error()
	if strings.Contains(result, "secret-value") || !strings.Contains(result, "403") {
		t.Fatal("unsafe error formatting")
	}
	if strings.Contains(safe("network", errors.New("https://secret-value")).Error(), "secret-value") {
		t.Fatal("network error leaked details")
	}
}
