package console

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/transport"
)

// Older browsers may still submit an unsaved local preference with a command.
func (s *Server) accountMailConfig(ctx context.Context, legacy json.RawMessage) (mailRequestConfig, error) {
	raw, err := s.integrationSettings.LoadOptional(ctx, settings.Mail)
	if err != nil {
		return mailRequestConfig{}, errors.New("无法读取已保存的邮件配置，请检查邮件 API 配置和本机凭据存储")
	}
	if len(raw) == 0 {
		raw = legacy
	}
	if len(raw) != 0 {
		return settings.ParseMailRequest(raw)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.mail, nil
}

func storedProxyURL(raw json.RawMessage) (string, error) {
	var config struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return "", errors.New("代理配置格式无效")
	}
	url := strings.TrimSpace(config.URL)
	if _, err := transport.ParseProxy(url); err != nil {
		return "", errors.New("代理地址无效")
	}
	return url, nil
}

func (s *Server) applyAccountProxy(ctx context.Context, values map[string]any, useSaved bool) error {
	if !useSaved {
		return nil
	}
	raw, err := s.integrationSettings.LoadOptional(ctx, settings.Proxy)
	if err != nil {
		return errors.New("无法读取已保存的代理配置，请检查代理网络配置和本机凭据存储")
	}
	if len(raw) == 0 {
		return nil
	}
	url, err := storedProxyURL(raw)
	if err != nil {
		return err
	}
	values["proxyUrl"] = url
	return nil
}

func (s *Server) resolveActionProxy(ctx context.Context, values map[string]any) error {
	useSaved, _ := values["useSavedProxy"].(bool)
	delete(values, "useSavedProxy")
	return s.applyAccountProxy(ctx, values, useSaved)
}
