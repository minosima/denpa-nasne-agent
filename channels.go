package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// チャンネルの控え。denpa がスキャン結果を PUT /denpa/channels で預けてきて、
// GET /denpa/channels で読み戻す。エージェントは中身を解釈せず、
// 種別 (type) ごとの入れ替えと消去だけを行う。

type channelStore struct {
	mu    sync.Mutex
	path  string
	items []json.RawMessage
}

func loadChannelStore(dir string) (*channelStore, error) {
	s := &channelStore{path: filepath.Join(dir, "channels.json"), items: []json.RawMessage{}}
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.items); err != nil {
		return nil, err
	}
	if s.items == nil {
		s.items = []json.RawMessage{}
	}
	return s, nil
}

func channelType(raw json.RawMessage) string {
	var head struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &head)
	return head.Type
}

func (s *channelStore) list() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]json.RawMessage, len(s.items))
	copy(out, s.items)
	return out
}

// put は scanned に挙がった種別の控えを、新しい channels で入れ替える。
func (s *channelStore) put(channels []json.RawMessage, scanned []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var next []json.RawMessage
	for _, raw := range s.items {
		keep := true
		for _, t := range scanned {
			if channelType(raw) == t {
				keep = false
			}
		}
		if keep {
			next = append(next, raw)
		}
	}
	next = append(next, channels...)
	if err := s.saveLocked(next); err != nil {
		return err
	}
	s.items = next
	return nil
}

func (s *channelStore) deleteType(typ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var next []json.RawMessage
	for _, raw := range s.items {
		if channelType(raw) != typ {
			next = append(next, raw)
		}
	}
	if err := s.saveLocked(next); err != nil {
		return err
	}
	s.items = next
	return nil
}

func (s *channelStore) saveLocked(items []json.RawMessage) error {
	if items == nil {
		items = []json.RawMessage{}
	}
	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
