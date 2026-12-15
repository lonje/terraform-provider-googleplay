// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package play

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestImageContentType(t *testing.T) {
	for name, tc := range map[string]struct {
		content []byte
		want    string
		err     error
	}{
		"png":   {[]byte("\x89PNG\r\n\x1a\nrest"), ContentTypePNG, nil},
		"jpeg":  {[]byte{0xFF, 0xD8, 0xFF, 0xE1, 0x00}, ContentTypeJPEG, nil},
		"gif":   {[]byte("GIF89a"), "", ErrNotAnImage},
		"text":  {[]byte("hello"), "", ErrNotAnImage},
		"empty": {nil, "", ErrNotAnImage},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ImageContentType(tc.content)
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Errorf("ImageContentType = %q, %v; want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestNormalizeSHA256(t *testing.T) {
	sum := sha256.Sum256([]byte("image"))
	want := hex.EncodeToString(sum[:])

	for name, digest := range map[string]string{
		"lower-case hex":     want,
		"upper-case hex":     strings.ToUpper(want),
		"padded":             " " + want + "\n",
		"base64":             base64.StdEncoding.EncodeToString(sum[:]),
		"base64url":          base64.URLEncoding.EncodeToString(sum[:]),
		"unpadded base64":    base64.RawStdEncoding.EncodeToString(sum[:]),
		"unpadded base64url": base64.RawURLEncoding.EncodeToString(sum[:]),
	} {
		t.Run(name, func(t *testing.T) {
			if got := NormalizeSHA256(digest); got != want {
				t.Errorf("NormalizeSHA256(%q) = %q, want %q", digest, got, want)
			}
		})
	}

	if got := NormalizeSHA256("NotAHash"); got != "notahash" {
		t.Errorf("NormalizeSHA256 of something else = %q, want it lower-cased", got)
	}
}
