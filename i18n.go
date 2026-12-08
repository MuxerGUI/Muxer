package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	_ "embed"
)

//go:embed frontend/src/locales/zh-TW.json
var localeTWJSON []byte

//go:embed frontend/src/locales/en.json
var localeENJSON []byte

var (
	localeTW map[string]string
	localeEN map[string]string
)

var activeUILang atomic.Value

func init() {
	_ = json.Unmarshal(localeTWJSON, &localeTW)
	_ = json.Unmarshal(localeENJSON, &localeEN)
	if localeTW == nil {
		localeTW = map[string]string{}
	}
	if localeEN == nil {
		localeEN = map[string]string{}
	}
	activeUILang.Store("zh-CN")
}

func activeLang() string {
	if v, ok := activeUILang.Load().(string); ok && v != "" {
		return v
	}
	return "zh-CN"
}

func lookup(table map[string]string, msg string) (string, bool) {
	if v, ok := table[msg]; ok && v != "" {
		return v, true
	}
	if i := strings.IndexFunc(msg, func(r rune) bool { return r != ' ' }); i > 0 {
		if v, ok := table[msg[i:]]; ok && v != "" {
			return msg[:i] + v, true
		}
	}
	return "", false
}

func trStatic(msg string) string {
	if msg == "" || activeLang() == "zh-CN" {
		return msg
	}
	table := localeEN
	if activeLang() == "zh-TW" {
		table = localeTW
	}
	if v, ok := lookup(table, msg); ok {
		return v
	}
	return msg
}

func trfStatic(format string, args ...any) string {
	return fmt.Sprintf(trStatic(format), args...)
}

func errTr(format string, args ...any) error {
	return fmt.Errorf(trStatic(format), args...)
}

func normalizeLang(lang string) string {
	switch strings.TrimSpace(lang) {
	case "zh-TW", "zh-Hant":
		return "zh-TW"
	case "en", "en-US":
		return "en"
	default:
		return "zh-CN"
	}
}

func languagePath() string {
	d, err := os.UserConfigDir()
	if err != nil || d == "" {
		return ""
	}
	return filepath.Join(d, "Muxer", "language.txt")
}

func readStoredLanguage() string {
	p := languagePath()
	if p == "" {
		return "zh-CN"
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "zh-CN"
	}
	return normalizeLang(string(b))
}

func (a *App) language() string {
	if v, ok := a.uiLang.Load().(string); ok && v != "" {
		return v
	}
	return "zh-CN"
}

func (a *App) GetLanguage() string {
	return a.language()
}

func (a *App) SetLanguage(lang string) {
	lang = normalizeLang(lang)
	a.uiLang.Store(lang)
	activeUILang.Store(lang)
	p := languagePath()
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	_ = os.WriteFile(p, []byte(lang), 0644)
}

func (a *App) tr(msg string) string {
	if msg == "" || a.language() == "zh-CN" {
		return msg
	}
	table := localeEN
	if a.language() == "zh-TW" {
		table = localeTW
	}
	if v, ok := lookup(table, msg); ok {
		return v
	}
	return msg
}

func (a *App) trf(format string, args ...any) string {
	return fmt.Sprintf(a.tr(format), args...)
}

func (a *App) logf(level, format string, args ...any) {
	out := make([]any, len(args))
	copy(out, args)
	for i, arg := range out {
		s, ok := arg.(string)
		if !ok {
			continue
		}
		if next := a.tr(s); next != s {
			out[i] = next
		}
	}
	a.log(level, fmt.Sprintf(a.tr(format), out...))
}
