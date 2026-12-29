// Package wait reads the times in the steps files of actors.
package wait

import (
	"fmt"
	"time"
)

// Time is a time to wait, written like 5s or 2m.
type Time time.Duration

// UnmarshalText reads a time such as 5s.
func (t *Time) UnmarshalText(text []byte) error {
	d, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("wait %q is not a time such as 5s or 2m", text)
	}
	*t = Time(d)
	return nil
}

// MarshalText writes the time as UnmarshalText reads it.
func (t Time) MarshalText() ([]byte, error) { return []byte(time.Duration(t).String()), nil }
