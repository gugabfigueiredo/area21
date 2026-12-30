package hostile

import (
	"encoding/json"
	"errors"
)

type message struct {
	Type    string
	ID      string
	Author  string
	Kind    *int
	To      []string
	Answers string
}

func read(raw []byte) message {
	var parts []json.RawMessage
	var m message
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 || json.Unmarshal(parts[0], &m.Type) != nil {
		return message{}
	}
	if m.Type == "OK" && len(parts) > 1 {
		_ = json.Unmarshal(parts[1], &m.ID)
	}
	if m.Type != eventMessage || len(parts) < 2 {
		return m
	}
	var event struct {
		ID     string     `json:"id"`
		Author string     `json:"pubkey"`
		Kind   *int       `json:"kind"`
		Tags   [][]string `json:"tags"`
	}
	_ = json.Unmarshal(parts[len(parts)-1], &event)
	m.ID, m.Author, m.Kind = event.ID, event.Author, event.Kind
	for _, tag := range event.Tags {
		if len(tag) > 1 && tag[0] == "p" {
			m.To = append(m.To, tag[1])
		}
		if len(tag) > 1 && tag[0] == "e" && m.Answers == "" {
			m.Answers = tag[1]
		}
	}
	return m
}

func changeContent(raw []byte) ([]byte, error) {
	var parts []json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil || len(parts) == 0 {
		return nil, errors.New("not a Nostr message")
	}
	var event map[string]json.RawMessage
	var content string
	if json.Unmarshal(parts[len(parts)-1], &event) != nil || json.Unmarshal(event["content"], &content) != nil {
		return nil, errors.New("no event with content")
	}
	changed, err := json.Marshal(otherText(content))
	if err != nil {
		return nil, err
	}
	event["content"] = changed
	if parts[len(parts)-1], err = json.Marshal(event); err != nil {
		return nil, err
	}
	return json.Marshal(parts)
}

func otherText(text string) string {
	if text == "" {
		return "A"
	}
	letters := []rune(text)
	middle := len(letters) / 2
	if letters[middle] == 'A' {
		letters[middle] = 'B'
	} else {
		letters[middle] = 'A'
	}
	return string(letters)
}
