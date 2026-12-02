// Package telegramemoji retrieves static artwork for Telegram announcement previews.
package telegramemoji

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

var emojiID = regexp.MustCompile(`^[0-9]{1,20}$`)

func ValidID(id string) bool { return emojiID.MatchString(id) }

// Contains checks decoded Telegram entities and rich text for an actual emoji node.
func Contains(entities, rich any, id string) bool {
	var has func(any, int) bool
	has = func(value any, depth int) bool {
		if depth > 64 {
			return false
		}
		switch v := value.(type) {
		case []any:
			for _, child := range v {
				if has(child, depth+1) {
					return true
				}
			}
		case map[string]any:
			if v["type"] == "custom_emoji" && v["custom_emoji_id"] == id {
				return true
			}
			for _, child := range v {
				if has(child, depth+1) {
					return true
				}
			}
		}
		return false
	}
	return ValidID(id) && (has(entities, 0) || has(rich, 0))
}

type image struct {
	data []byte
	mime string
}

type Resolver struct {
	token  string
	client *http.Client
	slots  chan struct{}
	mu     sync.Mutex
	cache  map[string]image
}

func New(token string) *Resolver {
	return &Resolver{token: token, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		slots: make(chan struct{}, 4), cache: make(map[string]image)}
}

const maxBytes = 256 << 10

var unavailable = errors.New("emoji unavailable")

func (s *Resolver) get(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, unavailable
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, unavailable
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || len(data) > maxBytes {
		return nil, unavailable
	}
	return data, nil
}

func (s *Resolver) fetch(ctx context.Context, id string) (image, error) {
	api := "https://api.telegram.org/bot" + s.token + "/"
	data, err := s.get(ctx, api+"getCustomEmojiStickers?custom_emoji_ids="+url.QueryEscape(`["`+id+`"]`))
	var stickers struct {
		OK     bool
		Result []struct {
			ID        string `json:"custom_emoji_id"`
			File      string `json:"file_id"`
			Animated  bool   `json:"is_animated"`
			Video     bool   `json:"is_video"`
			Thumbnail struct {
				File string `json:"file_id"`
			}
		}
	}
	if err != nil || json.Unmarshal(data, &stickers) != nil || !stickers.OK || len(stickers.Result) != 1 || stickers.Result[0].ID != id {
		return image{}, unavailable
	}
	sticker := stickers.Result[0]
	fileID := sticker.File
	if sticker.Animated || sticker.Video {
		fileID = sticker.Thumbnail.File
	}
	if fileID == "" {
		return image{}, unavailable
	}
	data, err = s.get(ctx, api+"getFile?file_id="+url.QueryEscape(fileID))
	var file struct {
		OK     bool
		Result struct {
			Path string `json:"file_path"`
		}
	}
	if err != nil || json.Unmarshal(data, &file) != nil || !file.OK {
		return image{}, unavailable
	}
	p := file.Result.Path
	if p == "" || path.Clean(p) != p || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "..") || strings.ContainsAny(p, `\%?#`) {
		return image{}, unavailable
	}
	data, err = s.get(ctx, "https://api.telegram.org/file/bot"+s.token+"/"+p)
	if err != nil {
		return image{}, err
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/webp", "image/jpeg":
		return image{data, mime}, nil
	}
	return image{}, unavailable
}

func (s *Resolver) Serve(w http.ResponseWriter, r *http.Request, id string) {
	if s == nil || s.token == "" || !ValidID(id) {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	img, ok := s.cache[id]
	s.mu.Unlock()
	if !ok {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		case <-ctx.Done():
			http.NotFound(w, r)
			return
		}
		var err error
		img, err = s.fetch(ctx, id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		if len(s.cache) >= 64 {
			for key := range s.cache {
				delete(s.cache, key)
				break
			}
		}
		s.cache[id] = img
		s.mu.Unlock()
	}
	w.Header().Set("Content-Type", img.mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(img.data)
}
