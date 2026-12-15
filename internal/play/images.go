// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package play

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// The content types Google Play takes for graphics and screenshots.
const (
	ContentTypePNG  = "image/png"
	ContentTypeJPEG = "image/jpeg"
)

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// ErrNotAnImage is returned for a file that is neither a PNG nor a JPEG.
var ErrNotAnImage = errors.New("the file is neither a PNG nor a JPEG image, the formats Google Play takes")

// ImageContentType returns the content type to upload an image with, read
// from its first bytes rather than its name: image/png or image/jpeg.
func ImageContentType(content []byte) (string, error) {
	switch {
	case bytes.HasPrefix(content, pngSignature):
		return ContentTypePNG, nil
	case bytes.HasPrefix(content, []byte{0xFF, 0xD8, 0xFF}):
		return ContentTypeJPEG, nil
	}

	return "", ErrNotAnImage
}

// NormalizeSHA256 returns a SHA-256 digest as lower-case hex, the form
// Terraform's filesha256 gives and the form the API's Image.sha256 has been
// seen in (fastlane's supply compares it with Ruby's
// Digest::SHA256.file(path).hexdigest). A digest written in base64 is
// converted, so that a change of encoding on Google's side does not look like
// a change of every image. Anything else is returned lower-cased.
func NormalizeSHA256(digest string) string {
	digest = strings.TrimSpace(digest)
	if raw, err := hex.DecodeString(digest); err == nil && len(raw) == 32 {
		return strings.ToLower(digest)
	}
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding,
	} {
		if raw, err := encoding.DecodeString(digest); err == nil && len(raw) == 32 {
			return hex.EncodeToString(raw)
		}
	}

	return strings.ToLower(digest)
}
