package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/imroc/req/v3"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	openAIImagesGenerationsEndpoint = "/v1/images/generations"
	openAIImagesEditsEndpoint       = "/v1/images/edits"

	openAIImagesGenerationsURL = "https://api.openai.com/v1/images/generations"
	openAIImagesEditsURL       = "https://api.openai.com/v1/images/edits"

	openAIChatGPTStartURL                  = "https://chatgpt.com/"
	openAIChatGPTFilesURL                  = "https://chatgpt.com/backend-api/files"
	openAIImageBackendUserAgent            = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	openAIImageMaxDownloadBytes            = 20 << 20 // 20MB per image download
	openAIImageMaxUploadPartSize           = 50 << 20 // OpenAI's documented per-image limit for GPT image edits
	openAIImagesResponsesMainModel         = "gpt-5.6-luna"
	openAIImagesVerbatimPromptInstructions = "When invoking the image_generation tool, use the user's image prompt verbatim. Do not rewrite, expand, summarize, embellish, translate, normalize punctuation, or add or remove visual details or constraints. Preserve the original language, wording, capitalization, quotes, and punctuation exactly."
	openAIImageCompressMaxEdge             = 2048
	openAIImageCompressJPEGQuality         = 82
)

// OpenAIImagesMaxRequestBodyBytes limits the buffered request before parsing.
// It leaves room for one source image and one mask plus multipart framing.
const OpenAIImagesMaxRequestBodyBytes int64 = 24 << 20

// OpenAIImagesMaxUploadPartBytes bounds each image before local compression.
const OpenAIImagesMaxUploadPartBytes int64 = 10 << 20

// openAIImagesResponsesMainModelValue selects the Responses driver independently
// of the image_generation tool model. An environment override lets operators
// recover from upstream model retirement without rebuilding the gateway.
func openAIImagesResponsesMainModelValue() string {
	if model := strings.TrimSpace(os.Getenv("SUB2API_IMAGES_MAIN_MODEL")); model != "" {
		return model
	}
	return openAIImagesResponsesMainModel
}

type OpenAIImagesCapability string

const (
	OpenAIImagesCapabilityBasic  OpenAIImagesCapability = "images-basic"
	OpenAIImagesCapabilityNative OpenAIImagesCapability = "images-native"
	// Compatible provider models require the API-key Images passthrough path.
	OpenAIImagesCapabilityAPIKey OpenAIImagesCapability = "images-apikey"
)

type OpenAIImagesUpload struct {
	FieldName   string
	FileName    string
	ContentType string
	Data        []byte
	Width       int
	Height      int
}

type OpenAIImagesRequest struct {
	Endpoint           string
	ContentType        string
	Multipart          bool
	Model              string
	ExplicitModel      bool
	Prompt             string
	Stream             bool
	N                  int
	Size               string
	ExplicitSize       bool
	SizeTier           string
	ResponseFormat     string
	Quality            string
	Complexity         string
	Background         string
	OutputFormat       string
	Moderation         string
	InputFidelity      string
	Style              string
	OutputCompression  *int
	PartialImages      *int
	FrameCount         *int
	FrameDurationMS    *int
	SVG                *OpenAIImagesSVGOptions
	HasMask            bool
	HasNativeOptions   bool
	RequiredCapability OpenAIImagesCapability
	InputImageURLs     []string
	MaskImageURL       string
	Uploads            []OpenAIImagesUpload
	MaskUpload         *OpenAIImagesUpload
	MarkupImageURL     string
	MarkupUpload       *OpenAIImagesUpload
	Body               []byte
	bodyHash           string
	partDigest         string
}

// Keep SVG author options separate from the image model and its complexity.
type OpenAIImagesSVGOptions struct {
	Model     string `json:"model"`
	Reasoning *struct {
		Effort string `json:"effort,omitempty"`
	} `json:"reasoning,omitempty"`
}

func (r *OpenAIImagesRequest) ModerationBody() []byte {
	if r == nil {
		return nil
	}
	payload := map[string]any{}
	if prompt := strings.TrimSpace(r.Prompt); prompt != "" {
		payload["prompt"] = prompt
	}
	images := r.moderationImages()
	if len(images) > 0 {
		payload["images"] = images
	}
	if len(payload) == 0 {
		return nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	return body
}

func (r *OpenAIImagesRequest) moderationImages() []map[string]string {
	if r == nil {
		return nil
	}
	images := make([]map[string]string, 0, len(r.InputImageURLs)+len(r.Uploads)+1)
	for _, imageURL := range r.InputImageURLs {
		imageURL = strings.TrimSpace(imageURL)
		if imageURL != "" {
			images = append(images, map[string]string{"image_url": imageURL})
		}
	}
	for _, upload := range r.Uploads {
		if dataURL := upload.ModerationDataURL(); dataURL != "" {
			images = append(images, map[string]string{"image_url": dataURL})
		}
	}
	if maskURL := strings.TrimSpace(r.MaskImageURL); maskURL != "" {
		images = append(images, map[string]string{"image_url": maskURL})
	}
	if r.MaskUpload != nil {
		if dataURL := r.MaskUpload.ModerationDataURL(); dataURL != "" {
			images = append(images, map[string]string{"image_url": dataURL})
		}
	}
	if markupURL := strings.TrimSpace(r.MarkupImageURL); markupURL != "" {
		images = append(images, map[string]string{"image_url": markupURL})
	}
	if r.MarkupUpload != nil {
		if dataURL := r.MarkupUpload.ModerationDataURL(); dataURL != "" {
			images = append(images, map[string]string{"image_url": dataURL})
		}
	}
	return images
}

func (u OpenAIImagesUpload) ModerationDataURL() string {
	if len(u.Data) == 0 {
		return ""
	}
	contentType := strings.TrimSpace(u.ContentType)
	if contentType == "" {
		contentType = http.DetectContentType(u.Data)
	}
	if !strings.HasPrefix(strings.ToLower(contentType), "image/") {
		return ""
	}
	return fmt.Sprintf("data:%s;base64,%s", contentType, base64.StdEncoding.EncodeToString(u.Data))
}

func (r *OpenAIImagesRequest) IsEdits() bool {
	return r != nil && r.Endpoint == openAIImagesEditsEndpoint
}

func (r *OpenAIImagesRequest) HasImageInputs() bool {
	return r != nil && (len(r.InputImageURLs) > 0 ||
		len(r.Uploads) > 0 ||
		strings.TrimSpace(r.MaskImageURL) != "" ||
		r.MaskUpload != nil ||
		strings.TrimSpace(r.MarkupImageURL) != "" ||
		r.MarkupUpload != nil)
}

func (r *OpenAIImagesRequest) StickySessionSeed() string {
	if r == nil {
		return ""
	}
	parts := []string{
		"openai-images",
		strings.TrimSpace(r.Endpoint),
		strings.TrimSpace(r.Model),
		strings.TrimSpace(r.Size),
		strings.TrimSpace(r.Prompt),
	}
	seed := strings.Join(parts, "|")
	if strings.TrimSpace(r.Prompt) == "" && r.bodyHash != "" {
		seed += "|body=" + r.bodyHash
	}
	return seed
}

func (s *OpenAIGatewayService) ParseOpenAIImagesRequest(c *gin.Context, body []byte) (*OpenAIImagesRequest, error) {
	if c == nil || c.Request == nil {
		return nil, fmt.Errorf("missing request context")
	}
	endpoint := normalizeOpenAIImagesEndpointPath(c.Request.URL.Path)
	if endpoint == "" {
		return nil, fmt.Errorf("unsupported images endpoint")
	}

	contentType := strings.TrimSpace(c.GetHeader("Content-Type"))
	req := &OpenAIImagesRequest{
		Endpoint:    endpoint,
		ContentType: contentType,
		N:           1,
		Body:        body,
	}
	if len(body) > 0 {
		sum := sha256.Sum256(body)
		req.bodyHash = hex.EncodeToString(sum[:8])
	}

	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		req.Multipart = true
		if parseErr := parseOpenAIImagesMultipartRequest(body, contentType, req); parseErr != nil {
			return nil, parseErr
		}
	} else {
		if len(body) == 0 {
			return nil, fmt.Errorf("request body is empty")
		}
		if !gjson.ValidBytes(body) {
			return nil, fmt.Errorf("failed to parse request body")
		}
		if parseErr := parseOpenAIImagesJSONRequest(body, req); parseErr != nil {
			return nil, parseErr
		}
	}

	applyOpenAIImagesDefaults(req)
	// Composite middleware preserves multipart bodies, including their public
	// alias. Validate and forward the resolved model without altering uploads.
	if platform, _ := ResolvedTargetPlatformFromContext(c.Request.Context()); platform == PlatformOpenAI {
		if model, ok := ResolvedUpstreamModelFromContext(c.Request.Context()); ok {
			req.Model = model
		}
	}
	if err := validateCompatibleImagesModel(req.Model); err != nil {
		return nil, err
	}
	req.SizeTier = normalizeOpenAIImageSizeTier(req.Size)
	req.RequiredCapability = classifyOpenAIImagesCapability(req)
	return req, nil
}

func parseOpenAIImagesJSONRequest(body []byte, req *OpenAIImagesRequest) error {
	if modelResult := gjson.GetBytes(body, "model"); modelResult.Exists() {
		req.Model = strings.TrimSpace(modelResult.String())
		req.ExplicitModel = req.Model != ""
	}
	req.Prompt = strings.TrimSpace(gjson.GetBytes(body, "prompt").String())

	if streamResult := gjson.GetBytes(body, "stream"); streamResult.Exists() {
		if streamResult.Type != gjson.True && streamResult.Type != gjson.False {
			return fmt.Errorf("invalid stream field type")
		}
		req.Stream = streamResult.Bool()
	}

	if nResult := gjson.GetBytes(body, "n"); nResult.Exists() {
		if nResult.Type != gjson.Number {
			return fmt.Errorf("invalid n field type")
		}
		req.N = int(nResult.Int())
		if req.N <= 0 {
			return fmt.Errorf("n must be greater than 0")
		}
	}

	if sizeResult := gjson.GetBytes(body, "size"); sizeResult.Exists() {
		req.Size = strings.TrimSpace(sizeResult.String())
		req.ExplicitSize = req.Size != ""
	}
	req.ResponseFormat = strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "response_format").String()))
	req.Quality = strings.TrimSpace(gjson.GetBytes(body, "quality").String())
	req.Complexity = strings.TrimSpace(gjson.GetBytes(body, "complexity").String())
	req.Background = strings.TrimSpace(gjson.GetBytes(body, "background").String())
	req.OutputFormat = strings.TrimSpace(gjson.GetBytes(body, "output_format").String())
	req.Moderation = strings.TrimSpace(gjson.GetBytes(body, "moderation").String())
	req.InputFidelity = strings.TrimSpace(gjson.GetBytes(body, "input_fidelity").String())
	req.Style = strings.TrimSpace(gjson.GetBytes(body, "style").String())
	if outputCompression := gjson.GetBytes(body, "output_compression"); outputCompression.Exists() {
		if outputCompression.Type != gjson.Number {
			return fmt.Errorf("invalid output_compression field type")
		}
		v := int(outputCompression.Int())
		req.OutputCompression = &v
	}
	if partialImages := gjson.GetBytes(body, "partial_images"); partialImages.Exists() {
		if partialImages.Type != gjson.Number {
			return fmt.Errorf("invalid partial_images field type")
		}
		v := int(partialImages.Int())
		req.PartialImages = &v
	}
	for _, field := range []struct {
		name string
		dest any
	}{
		{"frame_count", &req.FrameCount},
		{"frame_duration_ms", &req.FrameDurationMS},
		{"svg", &req.SVG},
	} {
		if value := gjson.GetBytes(body, field.name); value.Exists() {
			if err := json.Unmarshal([]byte(value.Raw), field.dest); err != nil {
				return fmt.Errorf("invalid %s field: %w", field.name, err)
			}
		}
	}
	hasExplicitImagesField := false
	if images := gjson.GetBytes(body, "images"); images.Exists() && images.Type != gjson.Null {
		hasExplicitImagesField = true
		if !images.IsArray() {
			return fmt.Errorf("invalid images field type")
		}
		for _, item := range images.Array() {
			imageURL, err := extractOpenAIImagesJSONInputURL(item, "images[]")
			if err != nil {
				return err
			}
			if imageURL != "" {
				req.InputImageURLs = append(req.InputImageURLs, imageURL)
			}
		}
	}
	if singleImage := gjson.GetBytes(body, "image"); singleImage.Exists() && singleImage.Type != gjson.Null {
		hasExplicitImagesField = true
		switch {
		case singleImage.IsArray():
			for _, item := range singleImage.Array() {
				imageURL, err := extractOpenAIImagesJSONInputURL(item, "image[]")
				if err != nil {
					return err
				}
				if imageURL != "" {
					req.InputImageURLs = append(req.InputImageURLs, imageURL)
				}
			}
		default:
			imageURL, err := extractOpenAIImagesJSONInputURL(singleImage, "image")
			if err != nil {
				return err
			}
			if imageURL != "" {
				req.InputImageURLs = append(req.InputImageURLs, imageURL)
			}
		}
	}
	if mask := gjson.GetBytes(body, "mask"); mask.Exists() && mask.Type != gjson.Null {
		maskImageURL, err := extractOpenAIImagesJSONInputURL(mask, "mask")
		if err != nil {
			return err
		}
		if maskImageURL != "" {
			req.MaskImageURL = maskImageURL
			req.HasMask = true
		}
	}
	if markup := gjson.GetBytes(body, "markup"); markup.Exists() && markup.Type != gjson.Null {
		if !markup.IsObject() {
			return fmt.Errorf("invalid markup field type")
		}
		if markup.Get("file_id").Exists() {
			return fmt.Errorf("markup.file_id is not supported (use markup.image_url instead)")
		}
		req.MarkupImageURL = strings.TrimSpace(markup.Get("image_url").String())
		if req.MarkupImageURL == "" {
			req.MarkupImageURL = strings.TrimSpace(markup.Get("url").String())
		}
		if req.MarkupImageURL == "" {
			return fmt.Errorf("markup.image_url is required")
		}
	}
	if (req.IsEdits() || hasExplicitImagesField || req.MaskImageURL != "" || req.MarkupImageURL != "") && len(req.InputImageURLs) == 0 {
		return fmt.Errorf("images[].image_url is required")
	}
	req.HasNativeOptions = hasOpenAINativeImageOptions(func(path string) bool {
		v := gjson.GetBytes(body, path)
		return v.Exists() && v.Type != gjson.Null
	})
	return nil
}

func extractOpenAIImagesJSONInputURL(value gjson.Result, field string) (string, error) {
	if !value.Exists() || value.Type == gjson.Null {
		return "", nil
	}
	if value.Type == gjson.String {
		trimmed := strings.TrimSpace(value.String())
		if trimmed == "" {
			return "", fmt.Errorf("%s.image_url is required", field)
		}
		return trimmed, nil
	}
	if !value.IsObject() {
		return "", fmt.Errorf("invalid %s field type", field)
	}
	if value.Get("file_id").Exists() {
		return "", fmt.Errorf("%s.file_id is not supported (use %s.image_url instead)", field, field)
	}
	if imageURL := strings.TrimSpace(value.Get("image_url").String()); imageURL != "" {
		return imageURL, nil
	}
	if imageURL := strings.TrimSpace(value.Get("url").String()); imageURL != "" {
		return imageURL, nil
	}
	return "", fmt.Errorf("%s.image_url is required", field)
}

func parseOpenAIImagesMultipartRequest(body []byte, contentType string, req *OpenAIImagesRequest) error {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return fmt.Errorf("invalid multipart content-type: %w", err)
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return fmt.Errorf("multipart boundary is required")
	}

	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	// Provider extensions such as seed can affect a paid result even if this
	// gateway does not parse them. Include all parts, not the random boundary.
	parts := sha256.New()
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read multipart body: %w", err)
		}
		name := strings.TrimSpace(part.FormName())
		if name == "" {
			_ = part.Close()
			continue
		}

		// Read one byte past the limit so an oversized part is rejected instead of
		// being cut short and forwarded upstream as a corrupt image.
		data, err := io.ReadAll(io.LimitReader(part, openAIImageMaxUploadPartSize+1))
		_ = part.Close()
		if err != nil {
			return fmt.Errorf("read multipart field %s: %w", name, err)
		}
		if len(data) > openAIImageMaxUploadPartSize {
			return fmt.Errorf("multipart field %q exceeds the %d MB per-part limit", name, openAIImageMaxUploadPartSize>>20)
		}

		fileName := strings.TrimSpace(part.FileName())
		fmt.Fprintf(parts, "%q:%q:%q:%x;", name, fileName, part.Header.Get("Content-Type"), sha256.Sum256(data))
		if fileName != "" {
			partContentType := strings.TrimSpace(part.Header.Get("Content-Type"))
			if (name == "mask" || name == "markup") && len(data) > 0 {
				width, height := parseOpenAIImageDimensions(part.Header)
				upload := OpenAIImagesUpload{
					FieldName:   name,
					FileName:    fileName,
					ContentType: partContentType,
					Data:        data,
					Width:       width,
					Height:      height,
				}
				if name == "mask" {
					req.HasMask = true
					req.MaskUpload = &upload
				} else {
					req.HasNativeOptions = true
					req.MarkupUpload = &upload
				}
			}
			if name == "image" || strings.HasPrefix(name, "image[") {
				width, height := parseOpenAIImageDimensions(part.Header)
				req.Uploads = append(req.Uploads, OpenAIImagesUpload{
					FieldName:   name,
					FileName:    fileName,
					ContentType: partContentType,
					Data:        data,
					Width:       width,
					Height:      height,
				})
			}
			continue
		}

		value := strings.TrimSpace(string(data))
		switch name {
		case "model":
			req.Model = value
			req.ExplicitModel = value != ""
		case "prompt":
			req.Prompt = value
		case "size":
			req.Size = value
			req.ExplicitSize = value != ""
		case "response_format":
			req.ResponseFormat = strings.ToLower(value)
		case "stream":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("invalid stream field value")
			}
			req.Stream = parsed
		case "n":
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				return fmt.Errorf("n must be a positive integer")
			}
			req.N = n
		case "quality":
			req.Quality = value
			req.HasNativeOptions = true
		case "complexity":
			req.Complexity = value
			req.HasNativeOptions = true
		case "background":
			req.Background = value
			req.HasNativeOptions = true
		case "output_format":
			req.OutputFormat = value
			req.HasNativeOptions = true
		case "moderation":
			req.Moderation = value
			req.HasNativeOptions = true
		case "input_fidelity":
			req.InputFidelity = value
			req.HasNativeOptions = true
		case "style":
			req.Style = value
			req.HasNativeOptions = true
		case "output_compression":
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid output_compression field value")
			}
			req.OutputCompression = &n
			req.HasNativeOptions = true
		case "partial_images":
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid partial_images field value")
			}
			req.PartialImages = &n
			req.HasNativeOptions = true
		case "frame_count", "frame_duration_ms":
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid %s field value", name)
			}
			if name == "frame_count" {
				req.FrameCount = &n
			} else {
				req.FrameDurationMS = &n
			}
			req.HasNativeOptions = true
		case "svg":
			if err := json.Unmarshal(data, &req.SVG); err != nil {
				return fmt.Errorf("invalid svg field: %w", err)
			}
			req.HasNativeOptions = true
		default:
			if isOpenAINativeImageOption(name) && value != "" {
				req.HasNativeOptions = true
			}
		}
	}

	if len(req.Uploads) == 0 && (req.IsEdits() || req.MaskUpload != nil || req.MarkupUpload != nil) {
		return fmt.Errorf("image file is required")
	}
	req.partDigest = hex.EncodeToString(parts.Sum(nil))
	return nil
}

func (r *OpenAIImagesRequest) MultipartDigest() string { return r.partDigest }

func parseOpenAIImageDimensions(_ textproto.MIMEHeader) (int, int) {
	return 0, 0
}

// CompressOpenAIImagesMultipartRequest normalizes image-edit uploads before
// they are forwarded to an upstream model. It bounds the image dimensions and
// re-encodes opaque images as quality-controlled JPEG; masks and transparent
// images remain PNG so edit semantics are preserved.
func CompressOpenAIImagesMultipartRequest(body []byte, contentType string) ([]byte, string, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") {
		return body, contentType, nil
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return nil, "", fmt.Errorf("multipart boundary is required")
	}

	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for {
		part, nextErr := reader.NextPart()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			return nil, "", fmt.Errorf("read multipart body: %w", nextErr)
		}
		name := strings.TrimSpace(part.FormName())
		fileName := strings.TrimSpace(part.FileName())
		if fileName == "" || (name != "image" && !strings.HasPrefix(name, "image[") && name != "mask") {
			target, createErr := writer.CreatePart(cloneMultipartHeader(part.Header))
			if createErr != nil {
				_ = part.Close()
				return nil, "", fmt.Errorf("create multipart part %s: %w", name, createErr)
			}
			if _, copyErr := io.Copy(target, part); copyErr != nil {
				_ = part.Close()
				return nil, "", fmt.Errorf("copy multipart part %s: %w", name, copyErr)
			}
			_ = part.Close()
			continue
		}

		data, readErr := io.ReadAll(io.LimitReader(part, OpenAIImagesMaxUploadPartBytes+1))
		_ = part.Close()
		if readErr != nil {
			return nil, "", fmt.Errorf("read image file %s: %w", name, readErr)
		}
		if int64(len(data)) > OpenAIImagesMaxUploadPartBytes {
			return nil, "", fmt.Errorf("image file %s exceeds %d MB", name, OpenAIImagesMaxUploadPartBytes/(1<<20))
		}
		compressed, outputType, outputName, compressErr := compressOpenAIImagePart(data, fileName, name == "mask")
		if compressErr != nil {
			return nil, "", fmt.Errorf("compress image file %s: %w", name, compressErr)
		}
		if int64(len(compressed)) > OpenAIImagesMaxUploadPartBytes {
			return nil, "", fmt.Errorf("compressed image file %s exceeds %d MB", name, OpenAIImagesMaxUploadPartBytes/(1<<20))
		}

		header := cloneMultipartHeader(part.Header)
		header.Set("Content-Type", outputType)
		header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": name, "filename": outputName}))
		target, createErr := writer.CreatePart(header)
		if createErr != nil {
			return nil, "", fmt.Errorf("create compressed image part %s: %w", name, createErr)
		}
		if _, writeErr := target.Write(compressed); writeErr != nil {
			return nil, "", fmt.Errorf("write compressed image part %s: %w", name, writeErr)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("finalize compressed multipart body: %w", err)
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

func compressOpenAIImagePart(data []byte, fileName string, mask bool) ([]byte, string, string, error) {
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", "", fmt.Errorf("decode image: %w", err)
	}
	bounds := decoded.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	targetWidth, targetHeight := width, height
	if maxEdge := imageMaxInt(width, height); maxEdge > openAIImageCompressMaxEdge {
		scale := float64(openAIImageCompressMaxEdge) / float64(maxEdge)
		targetWidth = imageMaxInt(1, int(float64(width)*scale))
		targetHeight = imageMaxInt(1, int(float64(height)*scale))
	}
	resized := decoded
	if targetWidth != width || targetHeight != height {
		canvas := image.NewRGBA(image.Rect(0, 0, targetWidth, targetHeight))
		xdraw.CatmullRom.Scale(canvas, canvas.Bounds(), decoded, bounds, xdraw.Over, nil)
		resized = canvas
	}

	var output bytes.Buffer
	outputType := "image/jpeg"
	if mask || imageHasTransparency(resized) {
		outputType = "image/png"
		if err := png.Encode(&output, resized); err != nil {
			return nil, "", "", fmt.Errorf("encode PNG: %w", err)
		}
	} else if err := jpeg.Encode(&output, resized, &jpeg.Options{Quality: openAIImageCompressJPEGQuality}); err != nil {
		return nil, "", "", fmt.Errorf("encode JPEG: %w", err)
	}
	base := fileName
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		base = base[:dot]
	}
	ext := ".jpg"
	if outputType == "image/png" {
		ext = ".png"
	}
	return output.Bytes(), outputType, base + ext, nil
}

func imageHasTransparency(img image.Image) bool {
	if img == nil {
		return false
	}
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if _, _, _, alpha := img.At(x, y).RGBA(); alpha != 0xffff {
				return true
			}
		}
	}
	return false
}

func imageMaxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func applyOpenAIImagesDefaults(req *OpenAIImagesRequest) {
	if req == nil {
		return
	}
	if req.N <= 0 {
		req.N = 1
	}
	if strings.TrimSpace(req.Model) != "" {
		req.Model = strings.TrimSpace(req.Model)
		return
	}
	req.Model = "gpt-image-2"
}

func isOpenAIImageGenerationModel(model string) bool {
	return IsGPTImageGenerationModel(model) || isGrokImageGenerationModel(model)
}

// IsGPTImageGenerationModel identifies the GPT native image-generation model family.
func IsGPTImageGenerationModel(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(model, "gpt-image-")
}

func isGrokImageGenerationModel(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	return model == "grok-imagine" ||
		model == "grok-imagine-edit" ||
		strings.HasPrefix(model, "grok-imagine-image")
}

func validateOpenAIImagesModel(model string) error {
	model = strings.TrimSpace(model)
	if isOpenAIImageGenerationModel(model) {
		return nil
	}
	if model == "" {
		return fmt.Errorf("images endpoint requires an image model")
	}
	return fmt.Errorf("images endpoint requires an image model, got %q", model)
}

// Keep this separate from isOpenAIImageGenerationModel: that predicate also
// drives native Responses tool conversion, pricing and rate-limit policy.
func isGeminiCompatibleImageModel(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(model, "gemini-") &&
		(strings.HasSuffix(model, "-image") || strings.Contains(model, "-image-"))
}

func validateCompatibleImagesModel(model string) error {
	if isGeminiCompatibleImageModel(model) {
		return nil
	}
	return validateOpenAIImagesModel(model)
}

// RequiredCapabilityForModel also applies the API-key-only fence when channel
// mapping introduces a compatible provider model after request parsing.
func (req *OpenAIImagesRequest) RequiredCapabilityForModel(model string) OpenAIImagesCapability {
	if isGeminiCompatibleImageModel(model) {
		return OpenAIImagesCapabilityAPIKey
	}
	return req.RequiredCapability
}

func normalizeOpenAIImagesEndpointPath(path string) string {
	trimmed := strings.TrimSpace(path)
	switch {
	case strings.Contains(trimmed, "/images/generations"):
		return openAIImagesGenerationsEndpoint
	case strings.Contains(trimmed, "/images/edits"):
		return openAIImagesEditsEndpoint
	default:
		return ""
	}
}

func classifyOpenAIImagesCapability(req *OpenAIImagesRequest) OpenAIImagesCapability {
	if req == nil {
		return OpenAIImagesCapabilityNative
	}
	if isGeminiCompatibleImageModel(req.Model) {
		return OpenAIImagesCapabilityAPIKey
	}
	if req.ExplicitModel || req.ExplicitSize {
		return OpenAIImagesCapabilityNative
	}
	model := strings.ToLower(strings.TrimSpace(req.Model))
	if !strings.HasPrefix(model, "gpt-image-") {
		return OpenAIImagesCapabilityNative
	}
	if req.Stream || req.N != 1 || req.HasMask || req.HasNativeOptions {
		return OpenAIImagesCapabilityNative
	}
	if (req.IsEdits() && !req.Multipart) || (!req.IsEdits() && req.HasImageInputs()) {
		return OpenAIImagesCapabilityNative
	}
	if req.ResponseFormat != "" && req.ResponseFormat != "b64_json" {
		return OpenAIImagesCapabilityNative
	}
	return OpenAIImagesCapabilityBasic
}

func hasOpenAINativeImageOptions(exists func(path string) bool) bool {
	for _, path := range []string{
		"background",
		"quality",
		"complexity",
		"style",
		"output_format",
		"output_compression",
		"moderation",
		"input_fidelity",
		"partial_images",
		"frame_count",
		"frame_duration_ms",
		"svg",
		"markup",
	} {
		if exists(path) {
			return true
		}
	}
	return false
}

func isOpenAINativeImageOption(name string) bool {
	switch strings.TrimSpace(strings.ToLower(name)) {
	case "background", "quality", "complexity", "style", "output_format", "output_compression", "moderation", "input_fidelity", "partial_images", "frame_count", "frame_duration_ms", "svg", "markup":
		return true
	default:
		return false
	}
}

func normalizeOpenAIImageSizeTier(size string) string {
	return NormalizeImageBillingTierOrDefault(size)
}

func (s *OpenAIGatewayService) ForwardImages(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *OpenAIImagesRequest,
	channelMappedModel string,
) (*OpenAIForwardResult, error) {
	if parsed == nil {
		return nil, fmt.Errorf("parsed images request is required")
	}
	if shouldSplitOpenAIImagesRequest(account, parsed, channelMappedModel) {
		return s.forwardOpenAIImagesIndependently(ctx, c, account, body, parsed, channelMappedModel)
	}
	if shouldAttemptAtomicOpenAIImagesRequest(account, parsed) {
		return s.forwardOpenAIImagesAPIKeyWithFallback(ctx, c, account, body, parsed, channelMappedModel)
	}
	return s.forwardOpenAIImagesOnce(ctx, c, account, body, parsed, channelMappedModel)
}

func (s *OpenAIGatewayService) forwardOpenAIImagesOnce(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *OpenAIImagesRequest,
	channelMappedModel string,
) (*OpenAIForwardResult, error) {
	switch account.Type {
	case AccountTypeAPIKey:
		return s.forwardOpenAIImagesAPIKey(ctx, c, account, body, parsed, channelMappedModel)
	case AccountTypeOAuth, AccountTypeSetupToken:
		return s.forwardOpenAIImagesOAuth(ctx, c, account, parsed, channelMappedModel)
	default:
		return nil, fmt.Errorf("unsupported account type: %s", account.Type)
	}
}

func shouldSplitOpenAIImagesRequest(account *Account, parsed *OpenAIImagesRequest, channelMappedModel string) bool {
	if account == nil || account.Type != AccountTypeOAuth || !isOpenAIImagesMultiOutputRequest(parsed) {
		return false
	}
	requestModel := strings.TrimSpace(parsed.Model)
	if mapped := strings.TrimSpace(channelMappedModel); mapped != "" {
		requestModel = mapped
	}
	return !usesCodexDirectImages(account.GetMappedModel(requestModel))
}

func shouldAttemptAtomicOpenAIImagesRequest(account *Account, parsed *OpenAIImagesRequest) bool {
	// API-key accounts may point at another OpenAI-compatible gateway. Try the
	// original n first so a capable remote gateway can record the operation as
	// one task, then fill missing outputs when that gateway ignores n.
	return account != nil && account.Type == AccountTypeAPIKey &&
		isOpenAIImagesMultiOutputRequest(parsed)
}

func isOpenAIImagesMultiOutputRequest(parsed *OpenAIImagesRequest) bool {
	return parsed != nil &&
		!parsed.Stream &&
		parsed.N > 1 && parsed.N <= 4 &&
		IsGPTImageGenerationModel(parsed.Model)
}

func (s *OpenAIGatewayService) forwardOpenAIImagesAPIKeyWithFallback(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *OpenAIImagesRequest,
	channelMappedModel string,
) (*OpenAIForwardResult, error) {
	startedAt := time.Now()
	captureCtx, recorder := newOpenAIImagesForwardCaptureContext(c, ctx, body, parsed.ContentType)
	combinedResult, forwardErr := s.forwardOpenAIImagesOnce(ctx, captureCtx, account, body, parsed, channelMappedModel)
	capturedBody := bytes.TrimSpace(recorder.Body.Bytes())
	if forwardErr != nil {
		copyOpenAIImagesCapturedError(c, recorder, capturedBody)
		return nil, forwardErr
	}
	if combinedResult == nil {
		return nil, fmt.Errorf("atomic image generation returned no forwarding result")
	}

	combinedTop, combinedData, combinedUsage, err := parseOpenAIImagesCapturedResponse(capturedBody)
	if err != nil {
		return nil, err
	}
	if len(combinedData) >= parsed.N {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), recorder.Header(), s.responseHeaderFilter)
		contentType := strings.TrimSpace(recorder.Header().Get("Content-Type"))
		if contentType == "" {
			contentType = "application/json; charset=utf-8"
		}
		c.Data(recorder.Code, contentType, capturedBody)
		return combinedResult, nil
	}

	responseHeader := recorder.Header().Clone()
	responseStatus := recorder.Code
	for len(combinedData) < parsed.N {
		outputIndex := len(combinedData)
		independentBody, independentContentType, err := rewriteOpenAIImagesIndependentRequest(
			body,
			parsed.ContentType,
			parsed.Prompt,
			outputIndex,
			parsed.N,
		)
		if err != nil {
			return nil, err
		}
		independent := *parsed
		independent.N = 1
		independent.Prompt = buildOpenAIImagesStandalonePrompt(parsed.Prompt, outputIndex, parsed.N)
		independent.ContentType = independentContentType
		independent.Body = independentBody
		if len(independentBody) > 0 {
			sum := sha256.Sum256(independentBody)
			independent.bodyHash = hex.EncodeToString(sum[:8])
		}

		fallbackCtx, fallbackRecorder := newOpenAIImagesForwardCaptureContext(c, ctx, independentBody, independentContentType)
		result, fallbackErr := s.forwardOpenAIImagesOnce(ctx, fallbackCtx, account, independentBody, &independent, channelMappedModel)
		fallbackBody := bytes.TrimSpace(fallbackRecorder.Body.Bytes())
		if fallbackErr != nil {
			markPartialImageBatch(combinedTop, len(combinedData), parsed.N)
			break
		}
		if result == nil {
			return nil, fmt.Errorf("fallback image output %d returned no forwarding result", outputIndex+1)
		}

		_, responseData, responseUsage, err := parseOpenAIImagesCapturedResponse(fallbackBody)
		if err != nil {
			return nil, fmt.Errorf("fallback image output %d: %w", outputIndex+1, err)
		}
		if len(responseData) == 0 {
			return nil, fmt.Errorf("fallback image output %d returned no image", outputIndex+1)
		}
		if remaining := parsed.N - len(combinedData); len(responseData) > remaining {
			responseData = responseData[:remaining]
		}
		combinedData = append(combinedData, responseData...)
		combinedUsage = mergeOpenAIImagesUsageObjects(combinedUsage, responseUsage)
		combinedResult = mergeOpenAIImagesForwardResults(combinedResult, result)
	}

	combinedResult.ImageCount = len(combinedData)
	combinedResult.Duration = time.Since(startedAt)
	encodedData, err := json.Marshal(combinedData)
	if err != nil {
		return nil, fmt.Errorf("encode atomic image outputs: %w", err)
	}
	combinedTop["data"] = encodedData
	if len(combinedUsage) > 0 {
		encodedUsage, err := json.Marshal(combinedUsage)
		if err != nil {
			return nil, fmt.Errorf("encode atomic image usage: %w", err)
		}
		combinedTop["usage"] = encodedUsage
	}
	combinedTop["requested_count"], _ = json.Marshal(parsed.N)
	combinedTop["completed_count"], _ = json.Marshal(len(combinedData))
	responseBody, err := json.Marshal(combinedTop)
	if err != nil {
		return nil, fmt.Errorf("encode atomic image response: %w", err)
	}
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), responseHeader, s.responseHeaderFilter)
	if responseStatus < http.StatusOK || responseStatus >= http.StatusMultipleChoices {
		responseStatus = http.StatusOK
	}
	c.Data(responseStatus, "application/json; charset=utf-8", responseBody)
	return combinedResult, nil
}

func (s *OpenAIGatewayService) forwardOpenAIImagesIndependently(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *OpenAIImagesRequest,
	channelMappedModel string,
) (*OpenAIForwardResult, error) {
	startedAt := time.Now()
	var (
		combinedResult *OpenAIForwardResult
		combinedTop    map[string]json.RawMessage
		combinedData   []json.RawMessage
		combinedUsage  map[string]any
		responseHeader http.Header
		responseStatus = http.StatusOK
	)

	for outputIndex := 0; outputIndex < parsed.N; outputIndex++ {
		independentBody, independentContentType, err := rewriteOpenAIImagesIndependentRequest(
			body,
			parsed.ContentType,
			parsed.Prompt,
			outputIndex,
			parsed.N,
		)
		if err != nil {
			return nil, err
		}
		independent := *parsed
		independent.N = 1
		independent.Prompt = buildOpenAIImagesStandalonePrompt(parsed.Prompt, outputIndex, parsed.N)
		independent.ContentType = independentContentType
		independent.Body = independentBody
		if len(independentBody) > 0 {
			sum := sha256.Sum256(independentBody)
			independent.bodyHash = hex.EncodeToString(sum[:8])
		}

		captureCtx, recorder := newOpenAIImagesForwardCaptureContext(c, ctx, independentBody, independentContentType)
		result, forwardErr := s.forwardOpenAIImagesOnce(ctx, captureCtx, account, independentBody, &independent, channelMappedModel)
		capturedBody := bytes.TrimSpace(recorder.Body.Bytes())
		if forwardErr != nil {
			if len(combinedData) > 0 {
				markPartialImageBatch(combinedTop, len(combinedData), parsed.N)
				break
			}
			copyOpenAIImagesCapturedError(c, recorder, capturedBody)
			return nil, forwardErr
		}
		if result == nil {
			return nil, fmt.Errorf("independent image output %d returned no forwarding result", outputIndex+1)
		}

		responseTop, responseData, responseUsage, err := parseOpenAIImagesCapturedResponse(capturedBody)
		if err != nil {
			return nil, fmt.Errorf("independent image output %d: %w", outputIndex+1, err)
		}
		if len(responseData) == 0 {
			return nil, fmt.Errorf("independent image output %d returned no image", outputIndex+1)
		}
		if combinedTop == nil {
			combinedTop = responseTop
			responseHeader = recorder.Header().Clone()
			responseStatus = recorder.Code
		}
		combinedData = append(combinedData, responseData...)
		combinedUsage = mergeOpenAIImagesUsageObjects(combinedUsage, responseUsage)
		combinedResult = mergeOpenAIImagesForwardResults(combinedResult, result)
	}

	if combinedResult == nil || len(combinedData) == 0 {
		return nil, fmt.Errorf("independent image generation returned no images")
	}
	combinedResult.ImageCount = len(combinedData)
	combinedResult.Duration = time.Since(startedAt)

	encodedData, err := json.Marshal(combinedData)
	if err != nil {
		return nil, fmt.Errorf("encode independent image outputs: %w", err)
	}
	combinedTop["data"] = encodedData
	if len(combinedUsage) > 0 {
		encodedUsage, err := json.Marshal(combinedUsage)
		if err != nil {
			return nil, fmt.Errorf("encode independent image usage: %w", err)
		}
		combinedTop["usage"] = encodedUsage
	}
	combinedTop["requested_count"], _ = json.Marshal(parsed.N)
	combinedTop["completed_count"], _ = json.Marshal(len(combinedData))
	responseBody, err := json.Marshal(combinedTop)
	if err != nil {
		return nil, fmt.Errorf("encode independent image response: %w", err)
	}
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), responseHeader, s.responseHeaderFilter)
	if responseStatus < http.StatusOK || responseStatus >= http.StatusMultipleChoices {
		responseStatus = http.StatusOK
	}
	c.Data(responseStatus, "application/json; charset=utf-8", responseBody)
	return combinedResult, nil
}

// Once any images exist, returning a failover error would discard them and
// rerun the entire batch. Only include usage from the successful responses.
func markPartialImageBatch(top map[string]json.RawMessage, completed, requested int) {
	top["partial_error"] = json.RawMessage(`{"code":"image_partial_result","message":"Some image outputs could not be delivered; do not resubmit the entire batch"}`)
	logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Images partial delivery completed=%d requested=%d", completed, requested)
}

func newOpenAIImagesForwardCaptureContext(c *gin.Context, ctx context.Context, body []byte, contentType string) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	recorderCtx, _ := gin.CreateTestContext(recorder)
	captureCtx := c.Copy()
	captureCtx.Writer = recorderCtx.Writer
	delete(captureCtx.Keys, openAIImagesJSONKeepaliveKey)
	request := c.Request.Clone(ctx)
	request.Body = io.NopCloser(bytes.NewReader(body))
	request.ContentLength = int64(len(body))
	request.Header = c.Request.Header.Clone()
	if strings.TrimSpace(contentType) != "" {
		request.Header.Set("Content-Type", contentType)
	}
	captureCtx.Request = request
	return captureCtx, recorder
}

func copyOpenAIImagesCapturedError(c *gin.Context, recorder *httptest.ResponseRecorder, body []byte) {
	if c == nil || recorder == nil || len(body) == 0 || recorder.Code < http.StatusBadRequest {
		return
	}
	for key, values := range recorder.Header() {
		for _, value := range values {
			c.Writer.Header().Add(key, value)
		}
	}
	c.Data(recorder.Code, recorder.Header().Get("Content-Type"), body)
}

func parseOpenAIImagesCapturedResponse(body []byte) (map[string]json.RawMessage, []json.RawMessage, map[string]any, error) {
	if len(body) == 0 || !json.Valid(body) {
		return nil, nil, nil, fmt.Errorf("upstream returned an invalid image response")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, nil, nil, fmt.Errorf("parse image response: %w", err)
	}
	var data []json.RawMessage
	if err := json.Unmarshal(top["data"], &data); err != nil {
		return nil, nil, nil, fmt.Errorf("parse image response data: %w", err)
	}
	var usage map[string]any
	if raw := top["usage"]; len(raw) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		_ = decoder.Decode(&usage)
	}
	delete(top, "data")
	delete(top, "usage")
	return top, data, usage, nil
}

func mergeOpenAIImagesUsageObjects(dst, src map[string]any) map[string]any {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]any, len(src))
	}
	for key, value := range src {
		switch typed := value.(type) {
		case json.Number:
			current, _ := dst[key].(json.Number)
			currentValue, _ := strconv.ParseInt(current.String(), 10, 64)
			valueInt, err := strconv.ParseInt(typed.String(), 10, 64)
			if err == nil {
				dst[key] = json.Number(strconv.FormatInt(currentValue+valueInt, 10))
			}
		case map[string]any:
			current, _ := dst[key].(map[string]any)
			dst[key] = mergeOpenAIImagesUsageObjects(current, typed)
		default:
			if _, exists := dst[key]; !exists {
				dst[key] = value
			}
		}
	}
	return dst
}

func mergeOpenAIImagesForwardResults(dst, src *OpenAIForwardResult) *OpenAIForwardResult {
	if src == nil {
		return dst
	}
	if dst == nil {
		copy := *src
		copy.ResponseHeaders = src.ResponseHeaders.Clone()
		copy.ImageOutputSizes = append([]string(nil), src.ImageOutputSizes...)
		copy.ImageSizeBreakdown = cloneImageSizeBreakdown(src.ImageSizeBreakdown)
		return &copy
	}
	addOpenAIUsage(&dst.Usage, src.Usage)
	dst.ImageCount += src.ImageCount
	dst.ImageOutputSizes = append(dst.ImageOutputSizes, src.ImageOutputSizes...)
	for size, count := range src.ImageSizeBreakdown {
		if dst.ImageSizeBreakdown == nil {
			dst.ImageSizeBreakdown = make(map[string]int)
		}
		dst.ImageSizeBreakdown[size] += count
	}
	return dst
}

func (s *OpenAIGatewayService) forwardOpenAIImagesAPIKey(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *OpenAIImagesRequest,
	channelMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	requestModel := strings.TrimSpace(parsed.Model)
	if mapped := strings.TrimSpace(channelMappedModel); mapped != "" {
		requestModel = mapped
	}
	if err := validateCompatibleImagesModel(requestModel); err != nil {
		return nil, err
	}
	upstreamModel := account.GetMappedModel(requestModel)
	if err := validateCompatibleImagesModel(upstreamModel); err != nil {
		return nil, err
	}
	SetOpsUpstreamModel(c, upstreamModel)
	logger.LegacyPrintf(
		"service.openai_gateway",
		"[OpenAI] Images request routing request_model=%s upstream_model=%s endpoint=%s account_type=%s",
		strings.TrimSpace(parsed.Model),
		upstreamModel,
		parsed.Endpoint,
		account.Type,
	)
	forwardBody, forwardContentType, err := rewriteOpenAIImagesModel(body, parsed.ContentType, upstreamModel)
	if err != nil {
		return nil, err
	}
	// 生图是长耗时、上游侧已产生实际成本的操作：客户端中途断开不应连带取消上游请求。
	// detachStreamUpstreamContext 在非流式时原样返回请求 context，于是客户端一断开
	// 就把已经在出图的上游调用打断成 context canceled，网关记 502、不扣费，而上游那边
	// 图已经生成并计费。同一端点的 OAuth 分支 forwardOpenAIImagesOAuth 以及 Grok 媒体
	// 路径本来就无条件脱钩，这里对齐；上游侧仍由 ResponseHeaderTimeout 兜底。
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx, s.openAIImageDrainTimeout())
	defer releaseUpstreamCtx()

	token, _, err := s.GetAccessToken(upstreamCtx, account)
	if err != nil {
		return nil, err
	}
	upstreamReq, err := s.buildOpenAIImagesRequest(upstreamCtx, c, account, forwardBody, forwardContentType, token, parsed.Endpoint)
	if err != nil {
		return nil, err
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	upstreamStart := time.Now()
	resp, err := s.doOpenAIUpstream(upstreamReq, proxyURL, account)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		if account.IsOpenAI() {
			transportErr := s.handleOpenAIUpstreamTransportError(upstreamCtx, c, account, err, true)
			if !parsed.Stream && classifyUpstreamTransportError(err) == upstreamTransportTransient {
				return nil, fmt.Errorf("%w: %w", ErrImageOutcomeUnknown, transportErr)
			}
			return nil, transportErr
		}
		safeErr := sanitizeUpstreamErrorMessage(err.Error())
		setOpsUpstreamError(c, 0, safeErr, "")
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: 0,
			UpstreamURL:        safeUpstreamURL(upstreamReq.URL.String()),
			Kind:               "request_error",
			Message:            safeErr,
		})
		if !parsed.Stream && classifyUpstreamTransportError(err) == upstreamTransportTransient {
			return nil, fmt.Errorf("%w: upstream request failed: %s", ErrImageOutcomeUnknown, safeErr)
		}
		return nil, fmt.Errorf("upstream request failed: %s", safeErr)
	}
	if resp.StatusCode >= 400 {
		respBody := s.readUpstreamErrorBody(resp)
		_ = resp.Body.Close()
		respBody = s.redactAgentIdentitySensitiveBody(upstreamCtx, account, respBody)
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
		if isOpenAIImagesInsufficientBalance(respBody) {
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				UpstreamURL:        safeUpstreamURL(upstreamReq.URL.String()),
				Kind:               "failover",
				Message:            OpenAIImagesInsufficientBalanceMessage,
			})
			s.coolOpenAIImagesInsufficientBalance(upstreamCtx, account)
			return nil, newOpenAIImagesInsufficientBalanceFailoverError(resp.StatusCode, resp.Header, respBody)
		}
		if s.shouldFailoverOpenAIUpstreamResponse(account, resp.StatusCode, upstreamMsg, respBody) {
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				UpstreamURL:        safeUpstreamURL(upstreamReq.URL.String()),
				Kind:               "failover",
				Message:            upstreamMsg,
			})
			shouldDisable := s.handleFailoverSideEffects(upstreamCtx, resp, account, respBody, upstreamModel)
			retryableOnSameAccount := !shouldDisable && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode)
			if account.IsOpenAIOAuthLike() && resp.StatusCode == http.StatusTooManyRequests {
				return nil, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, shouldDisable, retryableOnSameAccount)
			}
			if isOpenAIHTTPUpstreamAccessStateError(resp.StatusCode, upstreamMsg, respBody) {
				return nil, newOpenAIUpstreamFailoverError(resp.StatusCode, resp.Header, respBody, upstreamMsg, retryableOnSameAccount)
			}
			return nil, &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody, RetryableOnSameAccount: retryableOnSameAccount}
		}
		return s.handleOpenAIImagesErrorResponse(upstreamCtx, resp, c, account, upstreamModel)
	}
	defer func() { _ = resp.Body.Close() }()

	var usage OpenAIUsage
	var imageCount int
	var firstTokenMs *int
	if parsed.Stream && isEventStreamResponse(resp.Header) {
		streamUsage, streamCount, streamSizes, ttft, err := s.handleOpenAIImagesStreamingResponse(resp, c, startTime, nil)
		if err != nil {
			if streamCount > 0 {
				return &OpenAIForwardResult{
					RequestID:        resp.Header.Get("x-request-id"),
					UpstreamHeaders:  resp.Header,
					Usage:            streamUsage,
					Model:            requestModel,
					UpstreamModel:    upstreamModel,
					Stream:           parsed.Stream,
					ResponseHeaders:  resp.Header.Clone(),
					Duration:         time.Since(startTime),
					FirstTokenMs:     ttft,
					ImageEndpoint:    true,
					ImageCount:       streamCount,
					ImageSize:        parsed.SizeTier,
					ImageInputSize:   parsed.Size,
					ImageOutputSizes: streamSizes,
				}, err
			}
			return nil, err
		}
		usage = streamUsage
		imageCount = resolveBillableImageCount(streamCount, 0, imageCountBillingEnabled(getAPIKeyFromContext(c)))
		imageOutputSizes := streamSizes
		firstTokenMs = ttft
		return &OpenAIForwardResult{
			RequestID:        resp.Header.Get("x-request-id"),
			UpstreamHeaders:  resp.Header,
			Usage:            usage,
			Model:            requestModel,
			UpstreamModel:    upstreamModel,
			Stream:           parsed.Stream,
			ResponseHeaders:  resp.Header.Clone(),
			Duration:         time.Since(startTime),
			FirstTokenMs:     firstTokenMs,
			ImageEndpoint:    true,
			ImageCount:       imageCount,
			ImageSize:        parsed.SizeTier,
			ImageInputSize:   parsed.Size,
			ImageOutputSizes: imageOutputSizes,
		}, nil
	} else {
		nonStreamUsage, nonStreamCount, nonStreamSizes, err := s.handleOpenAIImagesNonStreamingResponse(upstreamCtx, resp, c, account, parsed)
		if err != nil {
			return nil, err
		}
		usage = nonStreamUsage
		imageCount = resolveBillableImageCount(nonStreamCount, parsed.N, imageCountBillingEnabled(getAPIKeyFromContext(c)))
		return &OpenAIForwardResult{
			RequestID:        resp.Header.Get("x-request-id"),
			UpstreamHeaders:  resp.Header,
			Usage:            usage,
			Model:            requestModel,
			UpstreamModel:    upstreamModel,
			Stream:           parsed.Stream,
			ResponseHeaders:  resp.Header.Clone(),
			Duration:         time.Since(startTime),
			FirstTokenMs:     firstTokenMs,
			ImageEndpoint:    true,
			ImageCount:       imageCount,
			ImageSize:        parsed.SizeTier,
			ImageInputSize:   parsed.Size,
			ImageOutputSizes: nonStreamSizes,
		}, nil
	}
}

func (s *OpenAIGatewayService) buildOpenAIImagesRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	contentType string,
	token string,
	endpoint string,
) (*http.Request, error) {
	targetURL := openAIImagesGenerationsURL
	if endpoint == openAIImagesEditsEndpoint {
		targetURL = openAIImagesEditsURL
	}
	baseURL := account.GetOpenAIBaseURL()
	if baseURL != "" {
		validatedURL, err := s.validateUpstreamBaseURL(baseURL)
		if err != nil {
			return nil, err
		}
		targetURL = buildOpenAIImagesURL(validatedURL, endpoint)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build openai authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	for key, values := range c.Request.Header {
		if !openaiPassthroughAllowedHeaders[strings.ToLower(key)] {
			continue
		}
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	customUA := account.GetOpenAIUserAgent()
	if customUA != "" {
		req.Header.Set("User-Agent", customUA)
	}
	if strings.TrimSpace(contentType) != "" {
		req.Header.Set("Content-Type", contentType)
	}
	// 账号级请求头覆写（仅 openai api_key 账号启用时生效；OAuth 路径 no-op）
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	return req, nil
}

func buildOpenAIImagesURL(base string, endpoint string) string {
	return buildOpenAIEndpointURL(base, endpoint)
}

func rewriteOpenAIImagesModel(body []byte, contentType string, model string) ([]byte, string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return body, contentType, nil
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		rewrittenBody, rewrittenType, rewriteErr := rewriteOpenAIImagesMultipartFields(body, contentType, []openAIImagesMultipartField{{name: "model", value: model}})
		return rewrittenBody, rewrittenType, rewriteErr
	}
	rewritten, err := sjson.SetBytes(body, "model", model)
	if err != nil {
		return nil, "", fmt.Errorf("rewrite image request model: %w", err)
	}
	return rewritten, contentType, nil
}

// rewriteOpenAIImagesIndependentRequest turns one item in a multi-output image
// request into a standalone upstream request. Each request asks for exactly one
// image so the model cannot satisfy n by composing several scenes on one canvas.
func rewriteOpenAIImagesIndependentRequest(body []byte, contentType, prompt string, outputIndex, outputCount int) ([]byte, string, error) {
	if outputCount <= 1 {
		return body, contentType, nil
	}
	if outputIndex < 0 || outputIndex >= outputCount {
		return nil, "", fmt.Errorf("invalid independent image output index")
	}
	standalonePrompt := buildOpenAIImagesStandalonePrompt(prompt, outputIndex, outputCount)
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		return rewriteOpenAIImagesMultipartFields(body, contentType, []openAIImagesMultipartField{
			{name: "n", value: "1"},
			{name: "prompt", value: standalonePrompt},
		})
	}
	rewritten, err := sjson.SetBytes(body, "n", 1)
	if err != nil {
		return nil, "", fmt.Errorf("rewrite image request count: %w", err)
	}
	rewritten, err = sjson.SetBytes(rewritten, "prompt", standalonePrompt)
	if err != nil {
		return nil, "", fmt.Errorf("rewrite image request prompt: %w", err)
	}
	return rewritten, contentType, nil
}

func buildOpenAIImagesStandalonePrompt(prompt string, outputIndex, outputCount int) string {
	return fmt.Sprintf(
		"Create exactly one standalone image for output %d of %d. Do not create a collage, grid, contact sheet, split-screen, diptych, triptych, or multi-panel composition. If the request mentions multiple images, produce one independent variation of the requested subject in this output.\n\nOriginal request:\n%s",
		outputIndex+1,
		outputCount,
		strings.TrimSpace(prompt),
	)
}

type openAIImagesMultipartField struct {
	name  string
	value string
}

func rewriteOpenAIImagesMultipartFields(body []byte, contentType string, fields []openAIImagesMultipartField) ([]byte, string, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, "", fmt.Errorf("parse multipart content-type: %w", err)
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return nil, "", fmt.Errorf("multipart boundary is required")
	}

	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	pending := make(map[string]string, len(fields))
	for _, field := range fields {
		pending[field.name] = field.value
	}

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read multipart body: %w", err)
		}

		formName := strings.TrimSpace(part.FormName())
		partHeader := cloneMultipartHeader(part.Header)
		target, err := writer.CreatePart(partHeader)
		if err != nil {
			_ = part.Close()
			return nil, "", fmt.Errorf("create multipart part: %w", err)
		}

		if value, ok := pending[formName]; ok && part.FileName() == "" {
			if _, err := target.Write([]byte(value)); err != nil {
				_ = part.Close()
				return nil, "", fmt.Errorf("rewrite multipart field %s: %w", formName, err)
			}
			delete(pending, formName)
			_ = part.Close()
			continue
		}
		if _, err := io.Copy(target, part); err != nil {
			_ = part.Close()
			return nil, "", fmt.Errorf("copy multipart part: %w", err)
		}
		_ = part.Close()
	}

	for _, field := range fields {
		value, ok := pending[field.name]
		if !ok {
			continue
		}
		if err := writer.WriteField(field.name, value); err != nil {
			return nil, "", fmt.Errorf("append multipart field %s: %w", field.name, err)
		}
		delete(pending, field.name)
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("finalize multipart body: %w", err)
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

func cloneMultipartHeader(src textproto.MIMEHeader) textproto.MIMEHeader {
	dst := make(textproto.MIMEHeader, len(src))
	for key, values := range src {
		copied := make([]string, len(values))
		copy(copied, values)
		dst[key] = copied
	}
	return dst
}

var ErrImageOutcomeUnknown = errors.New("image delivery outcome is unknown")

// An error envelope can arrive with status 200 (e.g. after a JSON heartbeat).
// Never count a requested n as proof that a result was generated.
func ValidImageResponse(body []byte) bool {
	if !json.Valid(body) {
		return false
	}
	if problem := gjson.GetBytes(body, "error"); problem.Exists() && problem.Type != gjson.Null {
		return false
	}
	data := gjson.GetBytes(body, "data")
	if !data.IsArray() {
		return false
	}
	valid := false
	data.ForEach(func(_, item gjson.Result) bool {
		for _, field := range []string{"url", "b64_json"} {
			v := item.Get(field)
			if v.Type == gjson.String && strings.TrimSpace(v.String()) != "" {
				valid = true
				return false
			}
		}
		return true
	})
	return valid
}

func (s *OpenAIGatewayService) handleOpenAIImagesNonStreamingResponse(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	parsed *OpenAIImagesRequest,
) (OpenAIUsage, int, []string, error) {
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return OpenAIUsage{}, 0, nil, fmt.Errorf("%w: %w", ErrImageOutcomeUnknown, s.newOpenAIBufferedReadFailoverError(ctx, c, account, resp, err))
	}
	if !parsed.Stream && !ValidImageResponse(body) {
		return OpenAIUsage{}, 0, nil, fmt.Errorf("%w: upstream returned no valid image", ErrImageOutcomeUnknown)
	}
	body = s.backfillOpenAIImagesB64JSON(ctx, account, parsed, body)
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	contentType := "application/json"
	if s.cfg != nil && !s.cfg.Security.ResponseHeaders.Enabled {
		if upstreamType := resp.Header.Get("Content-Type"); upstreamType != "" {
			contentType = upstreamType
		}
	}
	c.Data(resp.StatusCode, contentType, body)

	usage, _ := extractOpenAIUsageFromJSONBytes(body)
	return usage, extractOpenAIImageCountFromJSONBytes(body), collectOpenAIResponseImageOutputSizesFromJSONBytes(body), nil
}

func (s *OpenAIGatewayService) handleOpenAIImagesStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	startTime time.Time,
	direct *OpenAIImagesRequest,
) (OpenAIUsage, int, []string, *int, error) {
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if direct != nil || contentType == "" {
		contentType = "text/event-stream"
	}
	c.Status(resp.StatusCode)
	c.Header("Content-Type", contentType)

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		return OpenAIUsage{}, 0, nil, nil, fmt.Errorf("streaming is not supported by response writer")
	}

	usage := OpenAIUsage{}
	imageCounter := newOpenAIImageOutputCounter()
	var firstTokenMs *int
	clientDisconnected := false
	lastDownstreamWriteAt := time.Now()
	var fallbackBody bytes.Buffer
	fallbackBytes := int64(0)
	fallbackLimit := resolveUpstreamResponseReadLimit(s.cfg)
	seenSSEData := false
	fallbackTooLarge := false
	var sseData openAISSEDataAccumulator
	// Keep raw passthrough frames until their delimiter so a rejected event is
	// never completed downstream by the gateway's own error frame. These strings
	// share storage with sseData and are bounded by the same SSE event limits.
	var pendingRawLines []string
	discardRawEvent := func() {
		clear(pendingRawLines)
		pendingRawLines = pendingRawLines[:0]
	}
	flushRawEvent := func() {
		defer discardRawEvent()
		if clientDisconnected || len(pendingRawLines) == 0 {
			return
		}
		for _, line := range pendingRawLines {
			if _, writeErr := io.WriteString(c.Writer, line); writeErr != nil {
				clientDisconnected = true
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Images stream client disconnected, continue draining upstream for billing")
				return
			}
		}
		flusher.Flush()
		lastDownstreamWriteAt = time.Now()
	}
	defer discardRawEvent()
	var streamErr error
	finish := func() error {
		if direct == nil {
			return nil
		}
		if streamErr != nil {
			return streamErr
		}
		if !seenSSEData || imageCounter.Count() == 0 {
			return newOpenAIUpstreamStreamReadError(ErrOpenAIUpstreamStreamTruncated)
		}
		return nil
	}

	processSSEData := func(dataBytes []byte) {
		if streamErr != nil {
			return
		}
		seenSSEData = true
		fallbackBody.Reset()
		fallbackBytes = 0
		if direct != nil && strings.HasSuffix(gjson.GetBytes(dataBytes, "type").String(), ".completed") {
			if size := detectOpenAIImageResultSize(gjson.GetBytes(dataBytes, "b64_json").String()); size != "" {
				dataBytes, _ = sjson.SetBytes(dataBytes, "size", size)
			}
		}
		mergeOpenAIUsage(&usage, dataBytes)
		imageCounter.AddSSEData(dataBytes)
		if direct == nil || string(dataBytes) == "[DONE]" {
			return
		}
		if directUsage, ok := codexDirectImagesUsage(dataBytes); ok {
			mergeOpenAIUsageNonZero(&usage, directUsage)
		}
		if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
			observer.Observe(gjson.GetBytes(dataBytes, "model").String(), strings.HasSuffix(gjson.GetBytes(dataBytes, "type").String(), ".completed"))
		}
		if upstreamErr := openAIImagesUpstreamErrorFromSSEPayload(dataBytes); upstreamErr != nil {
			streamErr = upstreamErr
			if IsOpenAIImagesRetryableUpstreamError(upstreamErr) && imageCounter.Count() == 0 {
				return
			}
		}
		if !gjson.ValidBytes(dataBytes) {
			streamErr = newOpenAIUpstreamStreamReadError(fmt.Errorf("invalid image stream JSON"))
			return
		}
		eventType := gjson.GetBytes(dataBytes, "type").String()
		if direct != nil && strings.TrimSpace(direct.Model) != "" {
			dataBytes, _ = sjson.SetBytes(dataBytes, "model", strings.TrimSpace(direct.Model))
		}
		// 原生编辑事件可能仍使用 image_generation 前缀；对外维持既有编辑事件名。
		if strings.HasPrefix(eventType, "image_generation.") && direct.IsEdits() {
			eventType = strings.Replace(eventType, "image_generation.", "image_edit.", 1)
			dataBytes, _ = sjson.SetBytes(dataBytes, "type", eventType)
		}
		if direct.ResponseFormat == "url" {
			b64 := gjson.GetBytes(dataBytes, "b64_json").String()
			format := gjson.GetBytes(dataBytes, "output_format").String()
			if format == "" {
				format = direct.OutputFormat
			}
			dataBytes = codexDirectImageURL(dataBytes, "", format)
			// 既有流式契约在 url 模式同时保留 b64_json。
			if b64 != "" {
				dataBytes, _ = sjson.SetBytes(dataBytes, "b64_json", b64)
			}
		}
		if !clientDisconnected {
			if err := s.writeOpenAIImagesStreamEvent(c, flusher, eventType, dataBytes); err != nil {
				clientDisconnected = true
			} else {
				lastDownstreamWriteAt = time.Now()
			}
		}
	}

	flushSSEEvent := func() {
		flushRawEvent()
		sseData.Flush(processSSEData)
	}

	processLine := func(line []byte) {
		if len(line) == 0 {
			return
		}
		if firstTokenMs == nil {
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}
		rawLine := string(line)
		trimmedLine := strings.TrimRight(rawLine, "\r\n")
		if !clientDisconnected && direct == nil {
			pendingRawLines = append(pendingRawLines, rawLine)
			if trimmedLine == "" {
				flushRawEvent()
			}
		}
		if _, ok := extractOpenAISSEDataLine(trimmedLine); ok || strings.TrimSpace(trimmedLine) == "" {
			sseData.AddLine(trimmedLine, processSSEData)
			return
		}
		if !seenSSEData && !fallbackTooLarge {
			fallbackBytes += int64(len(line))
			if fallbackBytes <= fallbackLimit {
				_, _ = fallbackBody.Write(line)
			} else {
				fallbackTooLarge = true
				fallbackBody.Reset()
			}
		}
	}

	finalizeFallbackBody := func() {
		if seenSSEData || fallbackBody.Len() == 0 {
			return
		}
		body := bytes.TrimSpace(fallbackBody.Bytes())
		if len(body) == 0 {
			return
		}
		if direct != nil {
			// Codex edits can return a complete JSON image despite stream=true.
			// Deliver it as completion events before marking it successful, so a
			// paid image is neither discarded nor retried on another account.
			results, err := parseCodexDirectImagesResponse(body)
			if err != nil {
				streamErr = err
				return
			}
			createdAt := gjson.GetBytes(body, "created").Int()
			usageRaw := []byte(gjson.GetBytes(body, "usage").Raw)
			for i, result := range results {
				var eventUsage []byte
				if i == len(results)-1 {
					eventUsage = usageRaw
				}
				processSSEData(buildOpenAIImagesStreamCompletedPayload(openAIImagesStreamPrefix(direct)+".completed", result, direct.ResponseFormat, createdAt, eventUsage))
			}
			return
		}
		mergeOpenAIUsage(&usage, body)
		imageCounter.AddJSONResponse(body)
	}

	streamInterval := s.openAIImageStreamDataInterval()
	keepaliveInterval := s.openAIImageStreamKeepaliveInterval()
	if streamInterval <= 0 && keepaliveInterval <= 0 {
		reader := newBoundedSSELineReader(resp.Body, s.cfg)
		for {
			line, err := reader.ReadLine()
			if errors.Is(err, errSSETransportLimit) {
				discardRawEvent()
				s.tryWriteOpenAIImagesStreamLimitError(c, flusher, &clientDisconnected, &lastDownstreamWriteAt)
				_ = resp.Body.Close()
				return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, err
			}
			processLine(line)
			if err == io.EOF {
				break
			}
			if err != nil {
				flushSSEEvent()
				return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, err
			}
		}
		flushSSEEvent()
		finalizeFallbackBody()
		return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, finish()
	}

	type readEvent struct {
		line []byte
		err  error
	}
	events := make(chan readEvent, 16)
	done := make(chan struct{})
	queueBudget := newSSEQueueBudget(s.cfg)
	sendEvent := func(ev readEvent) bool {
		if !queueBudget.acquire(len(ev.line), done) {
			return false
		}
		select {
		case events <- ev:
			return true
		case <-done:
			queueBudget.release(len(ev.line))
			return false
		}
	}
	var lastReadAt int64
	atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
	go func() {
		defer close(events)
		reader := newBoundedSSELineReader(resp.Body, s.cfg)
		for {
			line, err := reader.ReadLine()
			if len(line) > 0 {
				atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
			}
			if len(line) > 0 && !sendEvent(readEvent{line: line}) {
				return
			}
			if err == io.EOF {
				return
			}
			if err != nil {
				_ = sendEvent(readEvent{err: err})
				return
			}
		}
	}()
	defer close(done)

	var intervalTicker *time.Ticker
	if streamInterval > 0 {
		intervalTicker = time.NewTicker(streamInterval)
		defer intervalTicker.Stop()
	}
	var intervalCh <-chan time.Time
	if intervalTicker != nil {
		intervalCh = intervalTicker.C
	}

	var keepaliveTicker *time.Ticker
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		defer keepaliveTicker.Stop()
	}
	var keepaliveCh <-chan time.Time
	if keepaliveTicker != nil {
		keepaliveCh = keepaliveTicker.C
	}

	for {
		select {
		case ev, ok := <-events:
			if ok {
				queueBudget.release(len(ev.line))
			}
			if !ok {
				flushSSEEvent()
				finalizeFallbackBody()
				return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, finish()
			}
			if ev.err != nil {
				if errors.Is(ev.err, errSSETransportLimit) {
					discardRawEvent()
					s.tryWriteOpenAIImagesStreamLimitError(c, flusher, &clientDisconnected, &lastDownstreamWriteAt)
					_ = resp.Body.Close()
					return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, ev.err
				}
				flushSSEEvent()
				return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, ev.err
			}
			processLine(ev.line)
		case <-intervalCh:
			lastRead := time.Unix(0, atomic.LoadInt64(&lastReadAt))
			if time.Since(lastRead) < streamInterval {
				continue
			}
			if clientDisconnected {
				return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, fmt.Errorf("image stream incomplete after timeout")
			}
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Images stream data interval timeout: interval=%s", streamInterval)
			_ = s.writeOpenAIImagesStreamEvent(c, flusher, "error", buildOpenAIImagesStreamErrorBody(fmt.Sprintf("upstream image stream idle for %s", streamInterval)))
			return usage, imageCounter.Count(), imageCounter.Sizes(), firstTokenMs, fmt.Errorf("image stream data interval timeout")
		case <-keepaliveCh:
			if clientDisconnected || time.Since(lastDownstreamWriteAt) < keepaliveInterval {
				continue
			}
			if _, writeErr := io.WriteString(c.Writer, ":\n\n"); writeErr != nil {
				clientDisconnected = true
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Images stream client disconnected during keepalive, continue draining upstream for billing")
				continue
			}
			flusher.Flush()
			lastDownstreamWriteAt = time.Now()
		}
	}
}

func (s *OpenAIGatewayService) openAIImageStreamDataInterval() time.Duration {
	if s == nil || s.cfg == nil || s.cfg.Gateway.ImageStreamDataIntervalTimeout <= 0 {
		return 0
	}
	return time.Duration(s.cfg.Gateway.ImageStreamDataIntervalTimeout) * time.Second
}

func (s *OpenAIGatewayService) openAIImageStreamKeepaliveInterval() time.Duration {
	if s == nil || s.cfg == nil || s.cfg.Gateway.ImageStreamKeepaliveInterval <= 0 {
		return 0
	}
	return time.Duration(s.cfg.Gateway.ImageStreamKeepaliveInterval) * time.Second
}

func extractOpenAIImagesBillableCountFromJSONBytes(body []byte) int {
	if count := extractOpenAIImageCountFromJSONBytes(body); count > 0 {
		return count
	}
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return 0
	}
	if count := int(gjson.GetBytes(body, "usage.images").Int()); count > 0 {
		return count
	}
	if count := int(gjson.GetBytes(body, "tool_usage.image_gen.images").Int()); count > 0 {
		return count
	}
	eventType := strings.TrimSpace(gjson.GetBytes(body, "type").String())
	if eventType == "" || !strings.HasSuffix(eventType, ".completed") {
		return 0
	}
	if gjson.GetBytes(body, "b64_json").Exists() || gjson.GetBytes(body, "url").Exists() {
		return 1
	}
	return 0
}

func mergeOpenAIUsage(dst *OpenAIUsage, body []byte) {
	if dst == nil {
		return
	}
	if parsed, ok := extractOpenAIUsageFromJSONBytes(body); ok {
		if parsed.InputTokens > 0 {
			dst.InputTokens = parsed.InputTokens
		}
		if parsed.OutputTokens > 0 {
			dst.OutputTokens = parsed.OutputTokens
		}
		if parsed.CacheReadInputTokens > 0 {
			dst.CacheReadInputTokens = parsed.CacheReadInputTokens
		}
		if parsed.ImageInputTokens > 0 {
			dst.ImageInputTokens = parsed.ImageInputTokens
		}
		if parsed.ImageOutputTokens > 0 {
			dst.ImageOutputTokens = parsed.ImageOutputTokens
		}
	}
}

func extractOpenAIImageCountFromJSONBytes(body []byte) int {
	return countOpenAIResponseImageOutputsFromJSONBytes(body)
}

type openAIImagePointerInfo struct {
	Pointer     string
	DownloadURL string
	B64JSON     string
	MimeType    string
	Prompt      string
}

func collectOpenAIImagePointers(body []byte) []openAIImagePointerInfo {
	if len(body) == 0 {
		return nil
	}
	prompt := ""
	for _, path := range []string{
		"message.metadata.dalle.prompt",
		"metadata.dalle.prompt",
		"revised_prompt",
	} {
		if value := strings.TrimSpace(gjson.GetBytes(body, path).String()); value != "" {
			prompt = value
			break
		}
	}
	matches := openAIImagePointerMatches(body)
	out := make([]openAIImagePointerInfo, 0, len(matches))
	for _, pointer := range matches {
		out = append(out, openAIImagePointerInfo{Pointer: pointer, Prompt: prompt})
	}
	return mergeOpenAIImagePointerInfos(out, collectOpenAIImageInlineAssets(body, prompt))
}

func openAIImagePointerMatches(body []byte) []string {
	raw := string(body)
	matches := make([]string, 0, 4)
	for _, prefix := range []string{"file-service://", "sediment://"} {
		start := 0
		for {
			idx := strings.Index(raw[start:], prefix)
			if idx < 0 {
				break
			}
			idx += start
			end := idx + len(prefix)
			for end < len(raw) {
				ch := raw[end]
				if ch != '-' && ch != '_' &&
					(ch < '0' || ch > '9') &&
					(ch < 'a' || ch > 'z') &&
					(ch < 'A' || ch > 'Z') {
					break
				}
				end++
			}
			matches = append(matches, raw[idx:end])
			start = end
		}
	}
	return dedupeStrings(matches)
}

func mergeOpenAIImagePointerInfos(existing []openAIImagePointerInfo, next []openAIImagePointerInfo) []openAIImagePointerInfo {
	if len(next) == 0 {
		return existing
	}
	seen := make(map[string]openAIImagePointerInfo, len(existing)+len(next))
	out := make([]openAIImagePointerInfo, 0, len(existing)+len(next))
	for _, item := range existing {
		if key := item.identityKey(); key != "" {
			seen[key] = item
		}
		out = append(out, item)
	}
	for _, item := range next {
		key := item.identityKey()
		if key == "" {
			continue
		}
		if existingItem, ok := seen[key]; ok {
			merged := mergeOpenAIImagePointerInfo(existingItem, item)
			if merged != existingItem {
				for i := range out {
					if out[i].identityKey() == key {
						out[i] = merged
						break
					}
				}
				seen[key] = merged
			}
			continue
		}
		seen[key] = item
		out = append(out, item)
	}
	return out
}

func (i openAIImagePointerInfo) identityKey() string {
	switch {
	case strings.TrimSpace(i.Pointer) != "":
		return "pointer:" + strings.TrimSpace(i.Pointer)
	case strings.TrimSpace(i.DownloadURL) != "":
		return "download:" + strings.TrimSpace(i.DownloadURL)
	case strings.TrimSpace(i.B64JSON) != "":
		b64 := strings.TrimSpace(i.B64JSON)
		if len(b64) > 64 {
			b64 = b64[:64]
		}
		return "b64:" + b64
	default:
		return ""
	}
}

func mergeOpenAIImagePointerInfo(existing, next openAIImagePointerInfo) openAIImagePointerInfo {
	merged := existing
	if strings.TrimSpace(merged.Pointer) == "" {
		merged.Pointer = next.Pointer
	}
	if strings.TrimSpace(merged.DownloadURL) == "" {
		merged.DownloadURL = next.DownloadURL
	}
	if strings.TrimSpace(merged.B64JSON) == "" {
		merged.B64JSON = next.B64JSON
	}
	if strings.TrimSpace(merged.MimeType) == "" {
		merged.MimeType = next.MimeType
	}
	if strings.TrimSpace(merged.Prompt) == "" {
		merged.Prompt = next.Prompt
	}
	return merged
}

func resolveOpenAIImageBytes(
	ctx context.Context,
	client *req.Client,
	headers http.Header,
	conversationID string,
	pointer openAIImagePointerInfo,
	errorBodyReadLimit int64,
) ([]byte, error) {
	if normalized := normalizeOpenAIImageBase64(pointer.B64JSON); normalized != "" {
		return base64.StdEncoding.DecodeString(normalized)
	}
	if downloadURL := strings.TrimSpace(pointer.DownloadURL); downloadURL != "" {
		return downloadOpenAIImageBytes(ctx, client, headers, downloadURL, errorBodyReadLimit)
	}
	if strings.TrimSpace(pointer.Pointer) == "" {
		return nil, fmt.Errorf("image asset is missing pointer, url, and base64 data")
	}
	downloadURL, err := fetchOpenAIImageDownloadURL(ctx, client, headers, conversationID, pointer.Pointer, errorBodyReadLimit)
	if err != nil {
		return nil, err
	}
	return downloadOpenAIImageBytes(ctx, client, headers, downloadURL, errorBodyReadLimit)
}

func normalizeOpenAIImageBase64(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(raw), "data:") {
		if idx := strings.Index(raw, ","); idx >= 0 && idx+1 < len(raw) {
			raw = raw[idx+1:]
		}
	}
	raw = strings.TrimSpace(raw)
	raw = strings.TrimRight(raw, "=") + strings.Repeat("=", (4-len(raw)%4)%4)
	if raw == "" {
		return ""
	}
	if _, err := base64.StdEncoding.DecodeString(raw); err != nil {
		return ""
	}
	return raw
}

func collectOpenAIImageInlineAssets(body []byte, fallbackPrompt string) []openAIImagePointerInfo {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return nil
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil
	}
	var out []openAIImagePointerInfo
	walkOpenAIImageInlineAssets(decoded, strings.TrimSpace(fallbackPrompt), &out)
	return out
}

func walkOpenAIImageInlineAssets(node any, prompt string, out *[]openAIImagePointerInfo) {
	switch value := node.(type) {
	case map[string]any:
		localPrompt := prompt
		for _, key := range []string{"revised_prompt", "image_gen_title", "prompt"} {
			if v, ok := value[key].(string); ok && strings.TrimSpace(v) != "" {
				localPrompt = strings.TrimSpace(v)
				break
			}
		}
		item := openAIImagePointerInfo{
			Prompt:      localPrompt,
			Pointer:     firstNonEmptyString(value["asset_pointer"], value["pointer"]),
			DownloadURL: firstNonEmptyString(value["download_url"], value["url"], value["image_url"]),
			B64JSON:     firstNonEmptyString(value["b64_json"], value["base64"], value["image_base64"]),
			MimeType:    firstNonEmptyString(value["mime_type"], value["mimeType"], value["content_type"]),
		}
		switch {
		case strings.HasPrefix(strings.TrimSpace(item.Pointer), "file-service://"),
			strings.HasPrefix(strings.TrimSpace(item.Pointer), "sediment://"),
			isLikelyOpenAIImageDownloadURL(item.DownloadURL),
			normalizeOpenAIImageBase64(item.B64JSON) != "":
			*out = append(*out, item)
		}
		for _, child := range value {
			walkOpenAIImageInlineAssets(child, localPrompt, out)
		}
	case []any:
		for _, child := range value {
			walkOpenAIImageInlineAssets(child, prompt, out)
		}
	}
}

func firstNonEmptyString(values ...any) string {
	for _, value := range values {
		if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func isLikelyOpenAIImageDownloadURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(raw), "data:image/") {
		return true
	}
	if !strings.HasPrefix(strings.ToLower(raw), "http://") && !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return false
	}
	lower := strings.ToLower(raw)
	return strings.Contains(lower, "/download") ||
		strings.Contains(lower, ".png") ||
		strings.Contains(lower, ".jpg") ||
		strings.Contains(lower, ".jpeg") ||
		strings.Contains(lower, ".webp")
}

func fetchOpenAIImageDownloadURL(
	ctx context.Context,
	client *req.Client,
	headers http.Header,
	conversationID string,
	pointer string,
	errorBodyReadLimit int64,
) (string, error) {
	url := ""
	allowConversationRetry := false
	switch {
	case strings.HasPrefix(pointer, "file-service://"):
		fileID := strings.TrimPrefix(pointer, "file-service://")
		url = fmt.Sprintf("%s/%s/download", openAIChatGPTFilesURL, fileID)
	case strings.HasPrefix(pointer, "sediment://"):
		attachmentID := strings.TrimPrefix(pointer, "sediment://")
		url = fmt.Sprintf("https://chatgpt.com/backend-api/conversation/%s/attachment/%s/download", conversationID, attachmentID)
		allowConversationRetry = true
	default:
		return "", fmt.Errorf("unsupported image pointer: %s", pointer)
	}

	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		var result struct {
			DownloadURL string `json:"download_url"`
		}
		resp, err := client.R().
			SetContext(ctx).
			SetHeaders(headerToMap(headers)).
			SetSuccessResult(&result).
			Get(url)
		if err != nil {
			lastErr = err
		} else if resp.IsSuccessState() && strings.TrimSpace(result.DownloadURL) != "" {
			return strings.TrimSpace(result.DownloadURL), nil
		} else {
			statusErr := newOpenAIImageStatusError(resp, "fetch image download url failed", errorBodyReadLimit)
			if !allowConversationRetry || !isOpenAIImageTransientConversationNotFoundError(statusErr) {
				return "", statusErr
			}
			lastErr = statusErr
		}
		if attempt == 7 {
			break
		}
		timer := time.NewTimer(750 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("fetch image download url failed")
	}
	return "", lastErr
}

func downloadOpenAIImageBytes(ctx context.Context, client *req.Client, headers http.Header, downloadURL string, errorBodyReadLimit int64) ([]byte, error) {
	request := client.R().
		SetContext(ctx).
		DisableAutoReadResponse()

	if strings.HasPrefix(downloadURL, openAIChatGPTStartURL) {
		downloadHeaders := cloneHTTPHeader(headers)
		downloadHeaders.Set("Accept", "image/*,*/*;q=0.8")
		downloadHeaders.Del("Content-Type")
		request.SetHeaders(headerToMap(downloadHeaders))
	} else {
		userAgent := strings.TrimSpace(headers.Get("User-Agent"))
		if userAgent == "" {
			userAgent = openAIImageBackendUserAgent
		}
		request.SetHeader("User-Agent", userAgent)
	}

	resp, err := request.Get(downloadURL)
	if err != nil {
		return nil, err
	}
	defer func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newOpenAIImageStatusError(resp, "download image bytes failed", errorBodyReadLimit)
	}
	return io.ReadAll(io.LimitReader(resp.Body, openAIImageMaxDownloadBytes))
}

type openAIImageStatusError struct {
	StatusCode      int
	Message         string
	ResponseBody    []byte
	ResponseHeaders http.Header
	RequestID       string
	URL             string
}

func (e *openAIImageStatusError) Error() string {
	if e == nil {
		return "openai image backend request failed"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("openai image backend request failed: status %d", e.StatusCode)
	}
	return "openai image backend request failed"
}

func newOpenAIImageStatusError(resp *req.Response, fallback string, errorBodyReadLimit int64) error {
	if resp == nil {
		if strings.TrimSpace(fallback) == "" {
			fallback = "openai image backend request failed"
		}
		return fmt.Errorf("%s", fallback)
	}

	statusCode := resp.StatusCode
	headers := http.Header(nil)
	requestID := ""
	requestURL := ""
	body := []byte(nil)

	if resp.Response != nil {
		headers = resp.Header.Clone()
		requestID = strings.TrimSpace(resp.Header.Get("x-request-id"))
		if resp.Request != nil && resp.Request.URL != nil {
			requestURL = resp.Request.URL.String()
		}
		if resp.Body != nil {
			if errorBodyReadLimit <= 0 {
				errorBodyReadLimit = openAIUpstreamErrorBodyReadLimit
			}
			body, _ = io.ReadAll(io.LimitReader(resp.Body, errorBodyReadLimit))
			_ = resp.Body.Close()
		}
	}

	message := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(body))
	if message == "" {
		prefix := strings.TrimSpace(fallback)
		if prefix == "" {
			prefix = "openai image backend request failed"
		}
		message = fmt.Sprintf("%s: status %d", prefix, statusCode)
	}

	return &openAIImageStatusError{
		StatusCode:      statusCode,
		Message:         message,
		ResponseBody:    body,
		ResponseHeaders: headers,
		RequestID:       requestID,
		URL:             requestURL,
	}
}

func isOpenAIImageTransientConversationNotFoundError(err error) bool {
	statusErr, ok := err.(*openAIImageStatusError)
	if !ok || statusErr == nil || statusErr.StatusCode != http.StatusNotFound {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(statusErr.Message))
	if strings.Contains(msg, "conversation_not_found") {
		return true
	}
	if strings.Contains(msg, "conversation") && strings.Contains(msg, "not found") {
		return true
	}
	bodyMsg := strings.ToLower(strings.TrimSpace(extractUpstreamErrorMessage(statusErr.ResponseBody)))
	if strings.Contains(bodyMsg, "conversation_not_found") {
		return true
	}
	return strings.Contains(bodyMsg, "conversation") && strings.Contains(bodyMsg, "not found")
}

func cloneHTTPHeader(src http.Header) http.Header {
	dst := make(http.Header, len(src))
	for key, values := range src {
		copied := make([]string, len(values))
		copy(copied, values)
		dst[key] = copied
	}
	return dst
}

func headerToMap(header http.Header) map[string]string {
	if len(header) == 0 {
		return nil
	}
	result := make(map[string]string, len(header))
	for key, values := range header {
		if len(values) == 0 {
			continue
		}
		result[key] = values[0]
	}
	return result
}

func dedupeStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// Image generation may continue long enough to incur upstream costs after the
// client disconnects. Keep its bounded billing drain aligned with image idle
// configuration, while preserving a safety limit if idle checks are disabled.
func (s *OpenAIGatewayService) openAIImageDrainTimeout() time.Duration {
	if timeout := s.openAIImageStreamDataInterval(); timeout > 0 {
		return timeout
	}
	return 900 * time.Second
}
