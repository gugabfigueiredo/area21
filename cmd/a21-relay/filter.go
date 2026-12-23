package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"fiatjaf.com/nostr"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
)

// WHY: the library's Filter cannot tell "until": 0 from no until at all https://pkg.go.dev/fiatjaf.com/nostr#Filter
type eventFilter struct {
	nostr.Filter
	since, until *nostr.Timestamp
}

func (f eventFilter) matches(ev nostr.Event) bool {
	return f.Matches(ev) &&
		(f.since == nil || ev.CreatedAt >= *f.since) &&
		(f.until == nil || ev.CreatedAt <= *f.until)
}

func decodeFilter(raw json.RawMessage) (eventFilter, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return eventFilter{}, errors.New("filter is not a JSON object")
	}
	var f eventFilter
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		value := fields[name]
		if string(value) == "null" {
			continue
		}
		if err := f.setField(name, value); err != nil {
			return eventFilter{}, fmt.Errorf("filter %s: %w", name, err)
		}
	}
	return f, nil
}

func (f *eventFilter) setField(name string, value json.RawMessage) (err error) {
	switch {
	case name == "ids":
		f.IDs, err = decodeList(value, func(raw json.RawMessage) (nostr.ID, error) { return nostrwire.DecodeHex32(raw) })
	case name == "authors":
		f.Authors, err = decodeList(value, func(raw json.RawMessage) (nostr.PubKey, error) { return nostrwire.DecodeHex32(raw) })
	case name == "kinds":
		f.Kinds, err = decodeList(value, nostrwire.DecodeKind)
	case name == "since":
		err = json.Unmarshal(value, &f.since)
	case name == "until":
		err = json.Unmarshal(value, &f.until)
	case name == "limit":
		err = json.Unmarshal(value, &f.Limit)
	case len(name) > 1 && strings.HasPrefix(name, "#"):
		var values []string
		if err = json.Unmarshal(value, &values); err != nil {
			return err
		}
		if f.Tags == nil {
			f.Tags = nostr.TagMap{}
		}
		f.Tags[name[1:]] = values
	}
	return err
}

func decodeList[T any](raw json.RawMessage, decodeItem func(json.RawMessage) (T, error)) ([]T, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]T, 0, len(items))
	for _, item := range items {
		value, err := decodeItem(item)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}
