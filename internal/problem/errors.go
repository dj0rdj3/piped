package problem

// ErrNotFound is the common public absence result across feature repositories.
var ErrNotFound = New(Missing, "record not found")
