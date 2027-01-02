package webchat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"strings"

	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
)

const (
	visionMaxImages        = 2
	visionMaxEncodedBytes  = 1 << 20 // 1 MiB per washed image
	visionMaxRawInputBytes = ingestMaxFileBytes
	visionMaxImageDim      = 4096
	visionMaxImagePixels   = 16_000_000
	visionMaxPromptBytes   = 4096
	visionMaxOutputBytes   = 12 << 10
)

var errVisionDisabled = errors.New("vision model disabled")

type visionMessage struct {
	Role    string   `json:"role"`
	Content string   `json:"content"`
	Images  []string `json:"images,omitempty"`
}

type visionOptions struct {
	NumPredict int `json:"num_predict"`
}

type visionPayload struct {
	Model    string          `json:"model"`
	Messages []visionMessage `json:"messages"`
	Stream   bool            `json:"stream"`
	Think    bool            `json:"think"`
	Options  visionOptions   `json:"options"`
}

// configuredVisionModel returns the opt-in local vision model name.
// Empty string (default) keeps cloud-to-local vision requests completely off,
// preventing version-skew 502s until the local relay is upgraded first.
func configuredVisionModel() string {
	return strings.TrimSpace(os.Getenv("WEBCHAT_VISION_MODEL"))
}

// sanitizeVisionImage validates PNG/JPEG input, decodes pixels within strict
// dimension bounds, and re-encodes a clean image with all EXIF/GPS/XMP/tEXt
// metadata stripped. Raw original uploads are never persisted.
func sanitizeVisionImage(raw []byte) ([]byte, string, error) {
	if len(raw) == 0 || len(raw) > visionMaxRawInputBytes {
		return nil, "", errInvalid
	}
	isPNG := len(raw) >= 8 && bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	isJPEG := len(raw) >= 3 && raw[0] == 0xff && raw[1] == 0xd8 && raw[2] == 0xff
	if !isPNG && !isJPEG {
		return nil, "", errInvalid
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || (format != "png" && format != "jpeg") {
		return nil, "", errInvalid
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > visionMaxImageDim || cfg.Height > visionMaxImageDim ||
		int64(cfg.Width)*int64(cfg.Height) > visionMaxImagePixels {
		return nil, "", errInvalid
	}
	img, decodedFmt, err := image.Decode(bytes.NewReader(raw))
	if err != nil || decodedFmt != format {
		return nil, "", errInvalid
	}

	if format == "png" {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil && buf.Len() <= visionMaxEncodedBytes {
			return buf.Bytes(), "image/png", nil
		}
	}
	for _, quality := range []int{85, 70} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", errInvalid
		}
		if buf.Len() <= visionMaxEncodedBytes {
			return buf.Bytes(), "image/jpeg", nil
		}
	}
	return nil, "", errInvalid
}

// analyzeVisionImages washes up to 2 user images (stripping EXIF/GPS), builds
// an independent visionPayload, and calls s.model.post directly without altering
// model.go. Raw image bytes are never stored in the database; output is wrapped
// as untrusted external data and marks the turn tainted.
func (s *server) analyzeVisionImages(ctx context.Context, prompt string, rawImages [][]byte) (string, error) {
	visionModel := configuredVisionModel()
	if visionModel == "" {
		return "", errVisionDisabled
	}
	prompt = strings.TrimSpace(stripInvisibleRunes(prompt))
	if prompt == "" || len(prompt) > visionMaxPromptBytes {
		return "", errInvalid
	}
	if len(rawImages) == 0 || len(rawImages) > visionMaxImages {
		return "", errInvalid
	}

	encoded := make([]string, 0, len(rawImages))
	for _, raw := range rawImages {
		clean, _, err := sanitizeVisionImage(raw)
		if err != nil {
			return "", err
		}
		encoded = append(encoded, base64.StdEncoding.EncodeToString(clean))
	}

	body, err := json.Marshal(visionPayload{
		Model: visionModel,
		Messages: []visionMessage{
			{Role: "system", Content: chat.WebchatPlainPrompt},
			{Role: "user", Content: prompt, Images: encoded},
		},
		Stream:  false,
		Think:   false,
		Options: visionOptions{NumPredict: 2048},
	})
	if err != nil {
		return "", errInvalid
	}

	resp, err := s.model.post(ctx, body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var result modelChunk
	rawResp, err := io.ReadAll(io.LimitReader(resp, 128<<10))
	resp.record(ctx, resp.atEOF)
	if err != nil || json.Unmarshal(rawResp, &result) != nil || !result.Done || result.Error != "" ||
		result.Message.Role != "assistant" || strings.TrimSpace(result.Message.Content) == "" ||
		len(result.Message.Content) > 32<<10 {
		return "", errModel
	}
	observe.Usage(ctx, result.Prompt, result.Completion)
	observe.OllamaTimings(ctx, nsToUS(result.LoadDuration), nsToUS(result.PromptEvalDuration), nsToUS(result.EvalDuration))

	markTurnTainted(ctx)
	return wrapBoundedUntrustedData("vision-model", "图片解析结果", strings.TrimSpace(result.Message.Content), visionMaxOutputBytes), nil
}
