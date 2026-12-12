package problem

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestDiagnosticCodesAreBoundedHostIdentifiersIndependentOfPrivateErrors(t *testing.T) {
	for _, code := range []string{"plugin_action_timeout", "a", "a" + strings.Repeat("1", 63)} {
		failure := NewCoded(Unavailable, code, "plugin stopped")
		if failure.Code() != code || failure.Kind() != Unavailable || failure.Error() != "plugin stopped" {
			t.Fatal("diagnostic changed the public failure")
		}
		wrapped := fmt.Errorf("private upstream details: %w", failure)
		public, ok := As(wrapped)
		if !ok || public != failure {
			t.Fatal("wrapped failure lost its public identity")
		}
	}
	for _, code := range []string{"", "1code", "UPPER", "with-dash", "private\nvalue", "postgres://user:secret@host/db", strings.Repeat("a", 65)} {
		if NewCoded(Unavailable, code, "safe").Code() != "" {
			t.Fatal("unsafe diagnostic identifier accepted")
		}
	}
	if New(Invalid, "invalid input").Code() != "" {
		t.Fatal("uncoded failures invented a diagnostic")
	}
	if _, ok := As(errors.New("private")); ok {
		t.Fatal("private errors became public")
	}
}
