package model

import (
	"encoding/json"
	"errors"
)

// CertificateVerification requires explicit JSON booleans. The standard bool
// decoder accepts null as false, which must never enable a trust exception.
type CertificateVerification map[string]bool

func (verification *CertificateVerification) UnmarshalJSON(data []byte) error {
	var values map[string]*bool
	if err := json.Unmarshal(data, &values); err != nil || values == nil {
		return errors.New("certificate verification settings must be an object of booleans")
	}
	result := CertificateVerification{}
	for connection, value := range values {
		if value == nil {
			return errors.New("certificate verification settings must use explicit booleans")
		}
		result[connection] = *value
	}
	*verification = result
	return nil
}
