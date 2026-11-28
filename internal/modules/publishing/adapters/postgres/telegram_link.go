package postgres

import (
	"regexp"
	"strconv"
	"strings"
)

var telegramUsername = regexp.MustCompile("^@[A-Za-z][A-Za-z0-9_]*$")

func TelegramMessageLink(dest string, thread *int64, message *string) *string {
	if message == nil {
		return nil
	}
	id, err := strconv.ParseInt(*message, 10, 64)
	if err != nil || id <= 0 {
		return nil
	}
	var path string
	if telegramUsername.MatchString(dest) {
		path = dest[1:]
	} else {
		chat, err := strconv.ParseInt(dest, 10, 64)
		if err != nil || chat > -1000000000001 || chat < -1997852516352 {
			return nil
		}
		path = "c/" + strconv.FormatInt(-chat-1000000000000, 10)
	}
	parts := []string{"https://t.me", path}
	if thread != nil {
		parts = append(parts, strconv.FormatInt(*thread, 10))
	}
	link := strings.Join(append(parts, *message), "/")
	return &link
}
