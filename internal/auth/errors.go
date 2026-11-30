package auth

import "errors"

// ErrUnavailable indicates that a credential lookup could not be completed.
var ErrUnavailable = errors.New("authentication data unavailable")
