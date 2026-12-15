package shrink

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/NickBevers/iglo-remote/remoteproto"
)

func TestLeaseCapabilities(t *testing.T) {
	const (
		protocol = remoteproto.HeaderProtocol
		version  = remoteproto.HeaderVersion
		profiles = remoteproto.HeaderProfiles

		badProtocol = "give one positive encoder protocol number"
		badProfiles = "give at least one known encoder profile"
	)
	legacy := capabilities{profiles: map[string]bool{"standard": true, "high": true, "upscale": true}}
	shrinkOnly := capabilities{protocol: 1, profiles: map[string]bool{"standard": true, "high": true}}
	for _, tc := range []struct {
		name      string
		headers   http.Header
		want      capabilities
		wantError string
	}{
		{name: "legacy", want: legacy},
		{name: "standard and high", headers: http.Header{protocol: {"1"}, profiles: {"standard,high"}}, want: shrinkOnly},
		{name: "empty profiles", headers: http.Header{protocol: {"1"}, profiles: {""}}, wantError: badProfiles},
		{name: "missing profiles", headers: http.Header{protocol: {"1"}}, wantError: badProfiles},
		{name: "unknown profiles", headers: http.Header{protocol: {"1"}, profiles: {"future,other"}}, wantError: badProfiles},
		{name: "zero protocol", headers: http.Header{protocol: {"0"}, profiles: {"standard"}}, wantError: badProtocol},
		{name: "invalid protocol", headers: http.Header{protocol: {"abc"}, profiles: {"standard"}}, wantError: badProtocol},
		{name: "duplicate protocol", headers: http.Header{protocol: {"1", "1"}, profiles: {"standard"}}, wantError: badProtocol},
		{name: "newer protocol", headers: http.Header{protocol: {"2"}, profiles: {"standard"}}, wantError: "encoder protocol 2 is too new"},
		{name: "long version", headers: http.Header{protocol: {"1"}, profiles: {"standard"}, version: {strings.Repeat("x", 257)}}, wantError: "invalid encoder version"},
		{name: "control in version", headers: http.Header{protocol: {"1"}, profiles: {"standard"}, version: {"v1\tdev"}}, wantError: "invalid encoder version"},
		{name: "version alone", headers: http.Header{version: {"v1"}}, wantError: badProtocol},
		{name: "empty version alone", headers: http.Header{version: {""}}, wantError: badProtocol},
		{name: "profiles alone", headers: http.Header{profiles: {"standard"}}, wantError: badProtocol},
		{name: "duplicate version", headers: http.Header{protocol: {"1"}, profiles: {"standard"}, version: {"v1", "v1"}}, wantError: "give at most one encoder version"},
		{name: "whitespace", headers: http.Header{protocol: {"1"}, profiles: {" standard ,\t high "}}, want: shrinkOnly},
		{name: "multiple profile headers", headers: http.Header{protocol: {"1"}, profiles: {"standard,future", "high"}}, want: shrinkOnly},
		{name: "version", headers: http.Header{protocol: {"1"}, profiles: {"standard,high"}, version: {"v1.2.3"}}, want: capabilities{protocol: 1, version: "v1.2.3", profiles: shrinkOnly.profiles}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := leaseCapabilities(tc.headers)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("got %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.protocol != tc.want.protocol || got.version != tc.want.version || !maps.Equal(got.profiles, tc.want.profiles) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
