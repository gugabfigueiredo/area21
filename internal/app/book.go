package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Belief is what the app holds true about the payment of an invoice.
type Belief string

const (
	Paid    Belief = "paid"
	NotPaid Belief = "not paid"
	Unknown Belief = "unknown"
)

// book is what the app remembers over a restart. It is saved before each request goes out, so none is sent twice by accident.
type book struct {
	path      string
	Purchases []entry `json:"purchases"`
}

type entry struct {
	Rounds   int     `json:"rounds"`
	Done     bool    `json:"done"`
	Belief   Belief  `json:"belief,omitempty"`
	Requests []asked `json:"requests,omitempty"`
}

type asked struct {
	ID         string `json:"id"`
	Method     string `json:"method"`
	Encryption string `json:"encryption"`
	Answered   bool   `json:"answered,omitempty"`
}

func (e entry) paymentSent() bool {
	return slices.ContainsFunc(e.Requests, func(a asked) bool { return a.Method == payInvoice })
}

func openBook(path string, purchases int) (*book, error) {
	b := &book{path: path}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		b.Purchases = make([]entry, purchases)
		return b, b.save()
	case err != nil:
		return nil, fmt.Errorf("read the book: %w", err)
	}
	if err := json.Unmarshal(raw, b); err != nil {
		return nil, fmt.Errorf("read the book: %w", err)
	}
	if len(b.Purchases) != purchases {
		return nil, errors.New("the book belongs to other steps")
	}
	return b, nil
}

func (b *book) save() error {
	raw, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("save the book: %w", err)
	}
	if err := replaceFile(b.path, raw); err != nil {
		return fmt.Errorf("save the book: %w", err)
	}
	return nil
}

// WHY: a rename replaces a file at once, so a crash leaves the old book or the new one and never half https://pubs.opengroup.org/onlinepubs/9799919799/functions/rename.html
func replaceFile(path string, raw []byte) error {
	next, err := os.CreateTemp(filepath.Dir(path), "book-*")
	if err != nil {
		return err
	}
	defer os.Remove(next.Name())
	_, err = next.Write(raw)
	if err = errors.Join(err, next.Sync(), next.Close()); err != nil {
		return err
	}
	return os.Rename(next.Name(), path)
}
