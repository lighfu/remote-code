package host

import (
	"net/http"
	"strconv"
	"strings"
)

const desktopClipboardLimit = 64 << 10

type desktopClip struct {
	Sequence uint32  `json:"sequence"`
	Text     *string `json:"text,omitempty"`
	TooLarge bool    `json:"tooLarge,omitempty"`
}

func registerDesktopClipboard(mux *http.ServeMux, supported bool, read func(*uint32) (desktopClip, error), write func(uint32, string) (desktopClip, error)) {
	registerDesktopJSON(mux, "GET /api/desktop/clipboard", "Clipboard sync", supported, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if r.Method == http.MethodHead {
			return nil, nil
		}
		var after *uint32
		if query := r.URL.Query(); query.Has("after") {
			seq, err := strconv.ParseUint(query.Get("after"), 10, 32)
			if err != nil {
				return nil, &HTTPError{400, "Invalid clipboard revision"}
			}
			n := uint32(seq)
			after = &n
		}
		return read(after)
	})
	registerDesktopJSON(mux, "POST /api/desktop/clipboard", "Clipboard sync", supported, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Sequence *uint32 `json:"sequence"`
			Text     *string `json:"text"`
		}
		if err := decodeJSONBody(w, r, desktopClipboardLimit*6+256, &body); err != nil || body.Sequence == nil || body.Text == nil || strings.ContainsRune(*body.Text, 0) {
			return nil, &HTTPError{400, "Invalid clipboard update"}
		}
		if len(*body.Text) > desktopClipboardLimit {
			return nil, &HTTPError{413, "Clipboard text exceeds 64 KiB"}
		}
		if r.Context().Err() != nil {
			return nil, nil
		}
		clip, err := write(*body.Sequence, *body.Text)
		return desktopClip{Sequence: clip.Sequence}, err
	})
}
