package model

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestCertificateExceptionsRequireExplicitBooleanValues(t *testing.T) {
	var verification CertificateVerification
	if err := json.Unmarshal([]byte(`{"verified":true,"exception":false}`), &verification); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(verification, CertificateVerification{"verified": true, "exception": false}) {
		t.Fatal("explicit certificate choices changed")
	}
	for _, input := range []string{"null", "[]", `"false"`, `{"pve":null}`, `{"pve":0}`, `{"pve":"false"}`, `{"pve":{}}`, "{invalid"} {
		previous := CertificateVerification{"existing": true}
		if err := json.Unmarshal([]byte(input), &previous); err == nil || !reflect.DeepEqual(previous, CertificateVerification{"existing": true}) {
			t.Fatal("non-boolean verification input changed trust", input, err)
		}
	}
	if err := json.Unmarshal([]byte(`{}`), &verification); err != nil || len(verification) != 0 || verification == nil {
		t.Fatal("empty verification object was not preserved", err)
	}
}
