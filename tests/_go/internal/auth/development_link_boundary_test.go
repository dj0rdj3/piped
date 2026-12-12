package auth

import (
	"reflect"
	"testing"
)

func TestDevelopmentAuthenticationIsAbsentFromReflectedServiceMethods(t *testing.T) {
	if _, found := reflect.TypeFor[*Service]().MethodByName("ResolveAPIKey"); found {
		t.Fatal("development authentication exposed to dependency reflection")
	}
}
