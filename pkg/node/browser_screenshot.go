package node

import (
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png" // the format that the driver returns

	"github.com/nanostack-dev/saltimbanque/steps"
)

// Limits of the pictures in a result. They travel inside it, in the event of the
// node and in the completion of the run.
const (
	maxBrowserScreenshots = 8
	// One place is for the picture of a failure.
	maxBrowserPictureSteps    = maxBrowserScreenshots - 1
	maxBrowserScreenshotBytes = 256 << 10
	maxBrowserPicturesBytes   = 1 << 20
	// The size that 8 pictures of the largest screen can have before they become JPEG. A
	// lower limit would drop the last one, which shows the failure. saltimbanque refuses a
	// larger screen, also that of a device with several pixels for each one of its viewport.
	maxBrowserScreenPixels    = 25_000_000
	maxBrowserScreenshotsPNG  = maxBrowserScreenshots * maxBrowserScreenPixels * bytesPerPixel
	bytesPerPixel             = 4
	browserScreenshotTooLarge = "too_large"
	browserScreenshotSecret   = "may_show_secret"
	browserScreenshotType     = "image/jpeg"
	// saltimbanque refuses this name in a step.
	browserFailurePicture = "failure"
)

// BrowserScreenshot is a picture of the page. Data is empty when Omitted says why.
type BrowserScreenshot struct {
	// Step is the position of the step in the list, from 0.
	Step int `json:"step"`
	// Name is the name given in the step, or "failure".
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Data        []byte `json:"data,omitempty"`
	Omitted     string `json:"omitted,omitempty"`
}

// browserPictureSteps counts the steps that take a picture.
func browserPictureSteps(list []steps.Step) int {
	count := 0
	for i := range list {
		if list[i].Verb() == steps.Screenshot {
			count++
		}
	}
	return count
}

// browserScreenshots turns the pictures into JPEG within the limits. A picture is
// never cut: one that stays too large is reported without its data, and so is one of
// a step before firstSafe, which may show a secret. The picture of a failure comes
// last and is the one that people need. It has the whole space, and becomes smaller
// until it fits. A picture of a device gets half its size when it is too large, because the
// screen of a phone has up to nine pixels where a viewport without a device has one.
func browserScreenshots(pictures []steps.Picture, firstSafe int, device bool) []BrowserScreenshot {
	out := make([]BrowserScreenshot, len(pictures))
	left := maxBrowserPicturesBytes
	for i := len(pictures) - 1; i >= 0; i-- {
		out[i] = BrowserScreenshot{Step: pictures[i].Step, Name: pictures[i].Name, ContentType: browserScreenshotType}
		if pictures[i].Step < firstSafe {
			out[i].Omitted = browserScreenshotSecret
			continue
		}
		decoded, _, err := image.Decode(bytes.NewReader(pictures[i].Bytes))
		if err != nil {
			out[i].Omitted = "unreadable"
			continue
		}
		if pictures[i].Name == browserFailurePicture {
			for !out[i].encode(decoded, left) {
				decoded = halfSize(decoded)
			}
		} else if limit := min(left, maxBrowserScreenshotBytes); !out[i].encode(decoded, limit) &&
			(!device || !out[i].encode(halfSize(decoded), limit)) {
			out[i].Omitted = browserScreenshotTooLarge
		}
		left -= len(out[i].Data)
	}
	return out
}

// encode writes the picture in the best quality that fits, and reports whether one does.
func (s *BrowserScreenshot) encode(picture image.Image, limit int) bool {
	s.Width, s.Height = picture.Bounds().Dx(), picture.Bounds().Dy()
	for _, quality := range []int{80, 60, 40} {
		var encoded bytes.Buffer
		// The encoder fails only for a side of more than 65535 pixels.
		err := jpeg.Encode(&encoded, picture, &jpeg.Options{Quality: quality})
		if err == nil && encoded.Len() <= limit {
			s.Data = encoded.Bytes()
			return true
		}
	}
	return false
}

// halfSize returns the picture with half the width and height. Each pixel is the mean
// of four, so that text stays readable.
func halfSize(picture image.Image) image.Image {
	const half = 2
	bounds := picture.Bounds()
	from := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(from, from.Rect, picture, bounds.Min, draw.Src)
	to := image.NewRGBA(image.Rect(0, 0, bounds.Dx()/half, bounds.Dy()/half))
	for i := range to.Pix {
		x, y, channel := i%to.Stride/bytesPerPixel, i/to.Stride, i%bytesPerPixel
		right, below := bytesPerPixel, from.Stride
		at := from.PixOffset(half*x, half*y) + channel
		sum := int(from.Pix[at]) + int(from.Pix[at+right]) + int(from.Pix[at+below]) + int(from.Pix[at+right+below])
		to.Pix[i] = uint8(sum / (half * half)) //nolint:gosec // the mean of four bytes
	}
	return to
}
