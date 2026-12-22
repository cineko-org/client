package application

import "errors"

// ErrSeatsContested marks a look that lost its seats to someone faster while others may still be free.
var ErrSeatsContested = errors.New("seats were taken while being chosen")
