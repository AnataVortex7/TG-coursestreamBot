package commands

import (
	"bytes"
	"context"
	"strings"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"

	"EverythingSuckz/fsb/internal/utils"
)

// buildReuploadedVideoMedia — download → re-upload (InputMediaUploadedDocument)
// केलेल्या video साठी thumbnail + video attribute तयार करतो.
//
// का लागतं: InputMediaUploadedDocument मध्ये Thumb दिलं नाही तर Telegram bot
// uploads साठी thumbnail स्वतः बनवत नाही (मूळ document ची thumbs re-upload
// मध्ये जात नाहीत). Colab worker (Pyrogram send_video(thumb=..., duration, w, h,
// supports_streaming=True)) हे सगळं स्वतः देतं म्हणून तिथे thumbnail येतो.
// हा helper main server वर तोच पॅटर्न देतो:
//
//	1) tmpPath मधून ffmpeg ने ≤320px, ≤200KB JPEG frame (extractFrameThumb)
//	2) नाही जमलं तर source document ची स्वतःची thumb download (srcDoc/srcAPI)
//	3) thumb upload करून InputMediaUploadedDocument.Thumb set
//	4) video attribute नसेल (mkv/document म्हणून आलेला) तर duration/W/H + streaming सह जोडतो
//
// Video नसेल (pdf/zip इ.) तर काहीच बदल न करता जसंच्या तसं media परत करतो.
// कुठलाही step fail झाला तरी error देत नाही — thumbnail शिवाय media तरी जातो.
func buildReuploadedVideoMedia(
	ctx context.Context,
	api *tg.Client,
	srcAPI *tg.Client, // source doc ची thumb download करायला (nil चालेल)
	upFile tg.InputFileClass,
	tmpPath string,
	mime string,
	attrs []tg.DocumentAttributeClass,
	srcDoc *tg.Document, // nil चालेल
) *tg.InputMediaUploadedDocument {
	media := &tg.InputMediaUploadedDocument{File: upFile, MimeType: mime, Attributes: attrs}

	hasVideoAttr := false
	for _, a := range attrs {
		if _, ok := a.(*tg.DocumentAttributeVideo); ok {
			hasVideoAttr = true
			break
		}
	}
	isVideo := hasVideoAttr || strings.HasPrefix(strings.ToLower(mime), "video/")
	if !isVideo {
		return media
	}

	var dur, w, h int
	if tmpPath != "" {
		dur, w, h = probeVideoMeta(tmpPath)
	}

	// video attribute नसेल तर Telegram file म्हणून दाखवतो (preview/thumb नाही)
	if !hasVideoAttr && w > 0 && h > 0 {
		va := &tg.DocumentAttributeVideo{SupportsStreaming: true, W: w, H: h}
		va.Duration = float64(dur)
		media.Attributes = append(append([]tg.DocumentAttributeClass{}, attrs...), va)
	}

	// ── thumbnail source ──
	var thumbSrc []byte
	if tmpPath != "" {
		thumbSrc = extractFrameThumb(tmpPath, dur)
	}
	if len(thumbSrc) == 0 && srcDoc != nil && srcAPI != nil {
		var bestType string
		var bestW int
		for _, sz := range srcDoc.Thumbs {
			if ps, ok := sz.(*tg.PhotoSize); ok && ps.W > bestW {
				bestW, bestType = ps.W, ps.Type
			}
		}
		if bestType != "" {
			dlCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			var buf bytes.Buffer
			_, dlErr := downloader.NewDownloader().Download(srcAPI, &tg.InputDocumentFileLocation{
				ID:            srcDoc.ID,
				AccessHash:    srcDoc.AccessHash,
				FileReference: srcDoc.FileReference,
				ThumbSize:     bestType,
			}).Stream(dlCtx, &buf)
			cancel()
			if dlErr == nil {
				thumbSrc = normalizeThumb(buf.Bytes()) // ≤320px, ≤200KB
			}
		}
	}
	if len(thumbSrc) == 0 {
		utils.Logger.Warn("video thumb मिळाला नाही — thumbnail शिवाय जातोय")
		return media
	}

	upCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	thumbFile, err := uploader.NewUploader(api).FromBytes(upCtx, "thumb.jpg", thumbSrc)
	if err != nil {
		utils.Logger.Warn("video thumb upload failed", zap.Error(err))
		return media
	}
	media.SetThumb(thumbFile)
	return media
}
