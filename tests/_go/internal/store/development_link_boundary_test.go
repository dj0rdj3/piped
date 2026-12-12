package store

import (
	"reflect"
	"testing"
)

func TestInternalStorageCapabilitiesAreAbsentFromReflectedMethodSets(t *testing.T) {
	methods := reflect.TypeFor[*Store]()
	for _, name := range []string{"CreateLocalAPIKey", "RevokeLocalAPIKey", "DeleteCompletedRun"} {
		if _, found := methods.MethodByName(name); found {
			t.Fatal("internal capability exposed to dependency reflection", name)
		}
	}
}
