package app

import (
	"testing"

	"freeman/internal/config"
)

func TestServerURL(t *testing.T) {
	cases := []struct {
		name     string
		addr     string
		basePath string
		want     string
	}{
		{
			name: "IPv4ワイルドカード",
			addr: "0.0.0.0:8108",
			want: "http://127.0.0.1:8108/",
		},
		{
			name: "IPv6ワイルドカード",
			addr: "[::]:8108",
			want: "http://127.0.0.1:8108/",
		},
		{
			name: "IPv4ループバック",
			addr: "127.0.0.1:8108",
			want: "http://127.0.0.1:8108/",
		},
		{
			name:     "ベースパス付き",
			addr:     "0.0.0.0:8108",
			basePath: "/freeman",
			want:     "http://127.0.0.1:8108/freeman/",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{
				cfg: &config.Config{
					Server: config.ServerConfig{BasePath: tc.basePath},
				},
			}
			if got := s.url(tc.addr); got != tc.want {
				t.Errorf("url(%q) = %q, want %q", tc.addr, got, tc.want)
			}
		})
	}
}
