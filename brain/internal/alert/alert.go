package alert

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Config struct {
	DiscordWebhook string `json:"discord_webhook"`
	TelegramToken  string `json:"telegram_token"`
	TelegramChatID string `json:"telegram_chat_id"`
	Enabled        bool   `json:"enabled"`
}

type Sender struct {
	mu     sync.Mutex
	cfg    Config
	client *http.Client
	last   map[string]time.Time // dedupe key → last sent
}

func New(cfg Config) *Sender {
	return &Sender{
		cfg:    cfg,
		client: &http.Client{Timeout: 8 * time.Second},
		last:   map[string]time.Time{},
	}
}

func (s *Sender) Update(cfg Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
}

func (s *Sender) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *Sender) Send(kind, title, body string) {
	s.SendCooldown(kind, title, body, 60*time.Second)
}

// SendCooldown sends an alert unless the same kind|title was sent within cool.
func (s *Sender) SendCooldown(kind, title, body string, cool time.Duration) {
	if cool <= 0 {
		cool = 60 * time.Second
	}
	s.mu.Lock()
	cfg := s.cfg
	key := kind + "|" + title
	if t, ok := s.last[key]; ok && time.Since(t) < cool {
		s.mu.Unlock()
		return
	}
	s.last[key] = time.Now()
	s.mu.Unlock()

	if !cfg.Enabled {
		return
	}
	msg := fmt.Sprintf("[%s] %s\n%s", strings.ToUpper(kind), title, body)
	if cfg.DiscordWebhook != "" {
		_ = s.postDiscord(cfg.DiscordWebhook, msg)
	}
	if cfg.TelegramToken != "" && cfg.TelegramChatID != "" {
		_ = s.postTelegram(cfg.TelegramToken, cfg.TelegramChatID, msg)
	}
}

func (s *Sender) postDiscord(url, content string) error {
	payload, _ := json.Marshal(map[string]string{"content": content})
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("discord status %d", res.StatusCode)
	}
	return nil
}

func (s *Sender) postTelegram(token, chatID, text string) error {
	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", token)
	payload, _ := json.Marshal(map[string]string{"chat_id": chatID, "text": text})
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("telegram status %d", res.StatusCode)
	}
	return nil
}
