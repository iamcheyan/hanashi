// Package images prepares explicitly requested local and clipboard attachments.
package images

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/iamcheyan/hoshi/internal/chat"
	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// ResizeOptions carries the image encoding limits for one Pi model.
type ResizeOptions struct {
	MaxWidth, MaxHeight, MaxBytes, MaxBase64Bytes, JPEGQuality int
}

const (
	maxInputBytes  = 32 * 1024 * 1024
	maxInputPixels = 40_000_000
	maxOutputBytes = 3_750_000
	maxOutputEdge  = 8000
)

var (
	errInvalidImage = errors.New("could not decode image; use a valid JPEG, PNG, GIF, WebP, or BMP")
	errInputPixels  = errors.New("source image exceeds the pixel limit")
	ErrImageRead    = errors.New("could not read image file")
	ErrImageConvert = errors.New("could not convert image to a supported inline image format")
	ErrImageResize  = errors.New("could not resize image below the inline image size limit")
)

// ImageMIME identifies the image containers supported by Read without decoding
// ordinary text files or relying on the path's extension.
func ImageMIME(name string) string {
	file, err := openImageFile(name)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	var header [12]byte
	n, _ := io.ReadFull(file, header[:])
	data := header[:n]
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case n == 12 && string(data[:4]) == "RIFF" && string(data[8:]) == "WEBP":
		return "image/webp"
	case n == 12 && string(data[:2]) == "BM" && data[6] == 0 && data[7] == 0 && data[8] == 0 && data[9] == 0:
		return "image/bmp"
	default:
		return ""
	}
}

// Read reads a supported regular local image file, stripping metadata and fitting the limits.
// maxEdge and maxBytes must be positive and within Bedrock's image limits.
func Read(name string, maxEdge, maxBytes int) (chat.Image, error) {
	return ReadWithOptions(name, ResizeOptions{MaxWidth: maxEdge, MaxHeight: maxEdge, MaxBytes: maxBytes, JPEGQuality: 80})
}

// ReadWithOptions reads an image using the model's dimensions, byte budget, and JPEG quality.
func ReadWithOptions(name string, options ResizeOptions) (chat.Image, error) {
	if err := checkResizeOptions(options); err != nil {
		return chat.Image{}, err
	}
	data, err := readImageBytes(name)
	if err != nil {
		return chat.Image{}, err
	}
	image, _, err := prepareImage(data, filepath.Base(name), false, options, true)
	return image, err
}

// ReadToolImage reports the original, orientation-corrected dimensions for the
// read tool. Disabling automatic resize keeps dimensions and enforces hard caps.
func ReadToolImage(name string, maxEdge, maxBytes int, autoResize bool) (chat.Image, image.Point, bool, error) {
	return ReadToolImageWithOptions(name, ResizeOptions{MaxWidth: maxEdge, MaxHeight: maxEdge, MaxBytes: maxBytes, JPEGQuality: 80}, autoResize)
}

// ReadToolImageWithOptions prepares an image using a model-specific Pi resize profile.
func ReadToolImageWithOptions(name string, options ResizeOptions, autoResize bool) (chat.Image, image.Point, bool, error) {
	if err := checkResizeOptions(options); err != nil {
		return chat.Image{}, image.Point{}, false, err
	}
	data, err := readImageBytes(name)
	if err != nil {
		return chat.Image{}, image.Point{}, false, fmt.Errorf("%w: %v", ErrImageRead, err)
	}
	img, original, err := prepareImage(data, filepath.Base(name), false, options, autoResize)
	resized := autoResize && (original != image.Pt(img.Width, img.Height) || exceedsByteBudget(len(data), options))
	if err != nil {
		kind := ErrImageResize
		if errors.Is(err, errInvalidImage) {
			kind = ErrImageConvert
		}
		return chat.Image{}, original, resized, fmt.Errorf("%w: %v", kind, err)
	}
	return img, original, resized, err
}

func readImageBytes(name string) ([]byte, error) {
	// Nonblocking open prevents a FIFO from hanging before we can reject it.
	file, err := openImageFile(name)
	if err != nil {
		return nil, ErrImageRead
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, ErrImageRead
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("image path must refer to a regular file")
	}
	if info.Size() > maxInputBytes {
		return nil, errors.New("source image file is too large")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxInputBytes+1))
	if err != nil {
		return nil, ErrImageRead
	}
	if len(data) > maxInputBytes {
		return nil, errors.New("source image file is too large")
	}
	return data, nil
}

func checkResizeOptions(options ResizeOptions) error {
	if options.MaxWidth < 1 || options.MaxWidth > maxOutputEdge || options.MaxHeight < 1 || options.MaxHeight > maxOutputEdge {
		return fmt.Errorf("image dimensions must be 1–%d pixels", maxOutputEdge)
	}
	if options.MaxBytes < 1 || options.MaxBytes > maxOutputBytes {
		return fmt.Errorf("image byte limit must be 1–%d bytes", maxOutputBytes)
	}
	if options.MaxBase64Bytes < 0 {
		return errors.New("base64 image byte limit must not be negative")
	}
	if options.JPEGQuality < 1 || options.JPEGQuality > 100 {
		return errors.New("JPEG quality must be 1–100")
	}
	return nil
}

func prepareImage(data []byte, name string, pngOnly bool, options ResizeOptions, autoResize bool) (chat.Image, image.Point, error) {
	if pngOnly && !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return chat.Image{}, image.Point{}, errInvalidImage
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return chat.Image{}, image.Point{}, errInvalidImage
	}
	if format != "jpeg" && format != "png" && format != "gif" && format != "webp" && format != "bmp" {
		return chat.Image{}, image.Point{}, errInvalidImage
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > maxInputPixels/config.Height {
		return chat.Image{}, image.Point{}, errInputPixels
	}
	img, err := decode(data, format)
	if err != nil {
		return chat.Image{}, image.Point{}, err
	}
	outputFormat := format
	normalizedData := data
	if format == "bmp" {
		outputFormat = "png"
		var normalized bytes.Buffer
		if err := png.Encode(&normalized, img); err != nil {
			return chat.Image{}, image.Point{}, err
		}
		normalizedData = normalized.Bytes()
	}
	original := img.Bounds().Size()
	if !autoResize && (original.X > options.MaxWidth || original.Y > options.MaxHeight) {
		return chat.Image{}, original, errors.New("image exceeds the edge limit")
	}
	_, needsOrientation := img.(oriented)
	if format != "bmp" && !needsOrientation && original.X <= options.MaxWidth && original.Y <= options.MaxHeight && !exceedsByteBudget(len(data), options) {
		return chat.Image{Data: data, Format: outputFormat, Width: original.X, Height: original.Y, Name: safeName(name, outputFormat)}, original, nil
	}
	if format == "bmp" && original.X <= options.MaxWidth && original.Y <= options.MaxHeight && !exceedsByteBudget(len(normalizedData), options) {
		return chat.Image{Data: normalizedData, Format: outputFormat, Width: original.X, Height: original.Y, Name: safeName(name, outputFormat)}, original, nil
	}
	if autoResize {
		result, err := fitToolImage(img, options)
		result.Name = safeName(name, result.Format)
		return result, original, err
	}
	encoded, size, err := fitImage(img, outputFormat, options, false)
	if err != nil {
		return chat.Image{}, image.Point{}, err
	}
	return chat.Image{Data: encoded, Format: outputFormat, Width: size.X, Height: size.Y, Name: safeName(name, outputFormat)}, original, nil
}

// Try Pi's PNG/JPEG order and quality steps while keeping Hoshi's byte cap.
func fitToolImage(img image.Image, options ResizeOptions) (chat.Image, error) {
	size := boundedImageSize(img.Bounds().Size(), options.MaxWidth, options.MaxHeight)
	for {
		scaled := scaleImage(img, size)
		encode := func(quality int) chat.Image {
			out := measuredBuffer{limit: options.MaxBytes}
			format := "jpeg"
			var err error
			if quality == 0 {
				format = "png"
				err = png.Encode(&out, scaled)
			} else {
				err = jpeg.Encode(&out, scaled, &jpeg.Options{Quality: quality})
			}
			if err != nil || out.size > options.MaxBytes || exceedsByteBudget(out.size, options) {
				return chat.Image{}
			}
			return chat.Image{Data: out.Bytes(), Format: format, Width: size.X, Height: size.Y}
		}
		pngImage, jpegImage := encode(0), encode(options.JPEGQuality)
		if len(jpegImage.Data) > 0 && (len(pngImage.Data) == 0 || len(jpegImage.Data) < len(pngImage.Data)) {
			return jpegImage, nil
		}
		if len(pngImage.Data) > 0 {
			return pngImage, nil
		}
		for _, quality := range qualitySteps(options.JPEGQuality) {
			if quality == options.JPEGQuality {
				continue
			}
			if result := encode(quality); len(result.Data) > 0 {
				return result, nil
			}
		}
		if size.X == 1 && size.Y == 1 {
			return chat.Image{}, errors.New("image cannot fit the byte limit")
		}
		size = image.Pt(max(1, size.X*3/4), max(1, size.Y*3/4))
	}
}

func qualitySteps(primary int) []int {
	steps := []int{primary, 85, 70, 55, 40}
	unique := steps[:0]
	for _, quality := range steps {
		if !slices.Contains(unique, quality) {
			unique = append(unique, quality)
		}
	}
	return unique
}

func fitImage(img image.Image, format string, options ResizeOptions, autoResize bool) ([]byte, image.Point, error) {
	img = thumbnail(img, options.MaxWidth, options.MaxHeight)
	fastPNG := png.Encoder{CompressionLevel: png.BestSpeed}
	tightPNG := png.Encoder{CompressionLevel: png.DefaultCompression}
	var out measuredBuffer
	out.limit = options.MaxBytes
	for {
		out.Reset()
		out.size = 0
		var err error
		if format == "png" {
			err = fastPNG.Encode(&out, img)
			// Only spend extra CPU on stronger PNG compression when BestSpeed
			// exceeded maxBytes, avoiding multi-second stalls on typical screenshots.
			if err == nil && out.size > options.MaxBytes {
				out.Reset()
				out.size = 0
				err = tightPNG.Encode(&out, img)
			}
		} else {
			err = jpeg.Encode(&out, img, &jpeg.Options{Quality: options.JPEGQuality})
		}
		if err != nil {
			return nil, image.Point{}, errors.New("could not encode image")
		}
		size := img.Bounds().Size()
		if out.size <= options.MaxBytes && !exceedsByteBudget(out.size, options) {
			return out.Bytes(), size, nil
		}
		if size.X == 1 && size.Y == 1 || !autoResize {
			return nil, image.Point{}, errors.New("image cannot fit the byte limit")
		}
		next := image.Pt(max(1, size.X*3/4), max(1, size.Y*3/4))
		if next == size {
			return nil, image.Point{}, errors.New("could not reduce image dimensions")
		}
		img = scaleImage(img, next)
	}
}

// Count the full encoding to inform the next reduction, but retain only what could be sent.
type measuredBuffer struct {
	bytes.Buffer
	limit, size int
}

func (b *measuredBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.size < b.limit {
		_, _ = b.Buffer.Write(p[:min(n, b.limit-b.size)])
	}
	b.size += n
	return n, nil
}

func thumbnail(img image.Image, maxWidth, maxHeight int) image.Image {
	return scaleImage(img, boundedImageSize(img.Bounds().Size(), maxWidth, maxHeight))
}

func boundedImageSize(size image.Point, maxWidth, maxHeight int) image.Point {
	if size.X <= maxWidth && size.Y <= maxHeight {
		return size
	}
	if size.X > maxWidth {
		size.Y = max(1, int(math.Floor(float64(size.Y*maxWidth)/float64(size.X)+0.5)))
		size.X = maxWidth
	}
	if size.Y > maxHeight {
		size.X = max(1, int(math.Floor(float64(size.X*maxHeight)/float64(size.Y)+0.5)))
		size.Y = maxHeight
	}
	return size
}

func scaleImage(img image.Image, size image.Point) image.Image {
	if img.Bounds().Size() == size {
		return img
	}
	src := img.Bounds()
	dst := image.NewNRGBA(image.Rectangle{Max: size})
	lanczos3.Scale(dst, dst.Bounds(), img, src, draw.Src, nil)
	return dst
}

var lanczos3 = &draw.Kernel{Support: 3, At: func(x float64) float64 {
	x = math.Abs(x)
	if x == 0 {
		return 1
	}
	if x >= 3 {
		return 0
	}
	px := math.Pi * x
	return (math.Sin(px) / px) * (math.Sin(px/3) / (px / 3))
}}

func encodedImageSize(rawBytes int) int { return ((rawBytes + 2) / 3) * 4 }

func exceedsByteBudget(rawBytes int, options ResizeOptions) bool {
	if options.MaxBase64Bytes > 0 {
		return encodedImageSize(rawBytes) >= options.MaxBase64Bytes
	}
	return rawBytes > options.MaxBytes
}

func safeName(name, format string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	name = path.Base(name)
	if len(name) >= 2 && name[1] == ':' && ((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z')) {
		name = name[2:]
	}
	if ext := path.Ext(name); len(ext) < len(name) {
		name = strings.TrimSuffix(name, ext)
	}
	name = strings.Trim(strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Categories["C"]) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, "")), " .")
	if name == "" {
		name = "image"
	}
	if format == "jpeg" {
		return name + ".jpg"
	}
	return name + ".png"
}
