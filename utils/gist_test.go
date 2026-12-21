package utils

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goark/pa-api/entity"
)

type gistTestTransport func(*http.Request) (*http.Response, error)

func (f gistTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestUpdateBookGistRegistrationTitle(t *testing.T) {
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })

	var markdown string
	http.DefaultTransport = gistTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPatch || req.URL.Path != "/gists/test" {
			t.Fatalf("unexpected Gist request: %s %s", req.Method, req.URL.Path)
		}
		var payload GistPayload
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		markdown = payload.Files["wishlist.md"].Content
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})

	books := []KindleBook{
		{
			Title:        "モンスターコミックス",
			URL:          "https://example.com/1?tag=example-22&ref=wishlist",
			CurrentPrice: 500,
			ReleaseDate:  entity.Date{Time: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
			CreatedAt:    time.Date(2025, 12, 20, 15, 0, 0, 0, time.UTC),
		},
		{
			Title:        "登録日なし",
			URL:          "https://example.com/2",
			CurrentPrice: 100,
			ReleaseDate:  entity.Date{Time: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)},
		},
	}

	want := "## 合計 2冊\n* [[2026-12-21]モンスターコミックス 👹 (500円)](https://example.com/1?tag=example-22&ref=wishlist \"created_at=2025-12-21\")\n* [[2026-12-19]登録日なし (100円)](https://example.com/2)"
	if err := UpdateBookGist("test", "wishlist.md", books, true); err != nil {
		t.Fatal(err)
	}
	if markdown != want {
		t.Fatalf("Gist Markdown = %q, want %q", markdown, want)
	}

	if err := UpdateBookGist("test", "wishlist.md", books, false); err != nil {
		t.Fatal(err)
	}
	if wantWithoutTitle := strings.Replace(want, ` "created_at=2025-12-21"`, "", 1); markdown != wantWithoutTitle {
		t.Fatalf("Gist Markdown without registration title = %q, want %q", markdown, wantWithoutTitle)
	}
}
