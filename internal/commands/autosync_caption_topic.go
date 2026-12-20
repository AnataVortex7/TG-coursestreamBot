// internal/commands/autosync_caption_topic.go
//
// Caption-based Auto-Topic routing for AutoSync tasks targeting a Forum Supergroup.
// Example: if task.TopicField = "Topic" and caption has "Topic: Mains Practice Batch 2026",
// all messages with that value automatically go into the "Mains Practice Batch 2026" topic;
// when the value changes, a new topic is automatically created and used.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/gotd/td/tg"
)

// asStripLeadingDecor removes leading whitespace, markdown (* _ ` ~), bullets, and
// emojis/symbols before the first letter/digit so lines like "📌 **Topic:** Polity"
// match the field keyword "Topic" cleanly.
func asStripLeadingDecor(line string) string {
	r := []rune(strings.TrimSpace(line))
	i := 0
	for i < len(r) {
		ch := r[i]
		if unicode.IsLetter(ch) || unicode.IsDigit(ch) {
			break
		}
		i++
	}
	return string(r[i:])
}

// asExtractCaptionTopic extracts the topic title and normalized dedupe key from caption
// for the given field keyword. Unicode-safe (works for English, Marathi, Hindi, etc.).
//   - maxWords <= 0: takes the complete rest of the line after the keyword/separator.
//   - maxWords > 0:  takes up to the first maxWords whitespace-separated words.
func asExtractCaptionTopic(caption, field string, maxWords int) (title, normKey string) {
	field = strings.TrimSpace(field)
	field = strings.TrimRight(field, ":-–—=| \t")
	if field == "" || strings.TrimSpace(caption) == "" {
		return "", ""
	}
	fieldRunes := []rune(strings.ToLower(field))

	for _, rawLine := range strings.Split(caption, "\n") {
		cleaned := asStripLeadingDecor(rawLine)
		if cleaned == "" {
			continue
		}
		cleanedRunes := []rune(cleaned)
		if len(cleanedRunes) <= len(fieldRunes) {
			continue
		}
		if strings.ToLower(string(cleanedRunes[:len(fieldRunes)])) != string(fieldRunes) {
			continue
		}
		rest := string(cleanedRunes[len(fieldRunes):])
		// Strip closing markdown around the keyword itself (e.g. **Topic**: Value)
		rest = strings.TrimLeft(rest, "*_`~")
		restTrim := strings.TrimLeft(rest, " \t")

		// Require either a separator (:, -, =, |) OR whitespace after the keyword
		// so "Topic" does not accidentally match "TopicsList".
		if len(rest) == 0 {
			continue
		}
		firstRest := []rune(restTrim)
		if len(firstRest) == 0 {
			continue
		}
		hasSep := firstRest[0] == ':' || firstRest[0] == '-' || firstRest[0] == '–' || firstRest[0] == '—' || firstRest[0] == '=' || firstRest[0] == '|'
		hasSpace := rest[0] == ' ' || rest[0] == '\t'
		if !hasSep && !hasSpace {
			continue
		}

		val := restTrim
		if hasSep {
			val = string(firstRest[1:])
		}
		val = strings.TrimSpace(val)
		val = strings.Trim(val, "*_`~")
		val = strings.TrimSpace(val)
		if val == "" {
			continue
		}

		words := strings.Fields(val)
		if len(words) == 0 {
			continue
		}
		if maxWords > 0 && len(words) > maxWords {
			words = words[:maxWords]
		}
		title = strings.Join(words, " ")
		if runes := []rune(title); len(runes) > 120 {
			title = strings.TrimSpace(string(runes[:120]))
		}
		normKey = strings.ToLower(title)
		return title, normKey
	}
	return "", ""
}

// asFindExistingForumTopic searches the destination forum group for an already-existing
// topic with the exact same normalized title so we never create duplicate topics.
func asFindExistingForumTopic(ctx context.Context, api *tg.Client, dst *asChat, title, normKey string) int {
	if api == nil || dst == nil {
		return 0
	}
	req := &tg.MessagesGetForumTopicsRequest{
		Peer:  dst.Peer,
		Limit: 50,
	}
	req.SetQ(title)
	res, err := api.MessagesGetForumTopics(ctx, req)
	if err != nil || res == nil {
		return 0
	}
	for _, tc := range res.Topics {
		ft, ok := tc.(*tg.ForumTopic)
		if !ok || ft.ID <= 1 {
			continue
		}
		ftNorm := strings.ToLower(strings.Join(strings.Fields(ft.Title), " "))
		if ftNorm == normKey {
			return ft.ID
		}
	}
	return 0
}

// asEnsureCaptionTopic returns the destination forum topic ID for a caption-derived topic:
//  1. Checks MongoDB cache first (0 API calls).
//  2. Searches existing Telegram forum topics (reuses existing topic -> zero duplicates).
//  3. Creates a new topic via Telegram API and caches the mapping in MongoDB.
func asEnsureCaptionTopic(ctx context.Context, userAPI, botAPI *tg.Client, t *db.AutoSyncTask, dst *asChat, title, normKey string) (int, error) {
	if normKey == "" || title == "" {
		return 0, nil
	}
	if d, ok := db.AutoSyncCaptionTopicGet(t.ID, normKey); ok {
		return d, nil
	}
	api := userAPI
	if api == nil {
		api = botAPI
	}
	if api == nil {
		return 0, errors.New("no telegram client available for topic creation")
	}

	// Reuse existing forum topic in destination group if one already has the same name
	if existingID := asFindExistingForumTopic(ctx, api, dst, title, normKey); existingID > 1 {
		_ = db.AutoSyncCaptionTopicPut(t.ID, normKey, title, existingID)
		return existingID, nil
	}

	created, err := utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
		return api.MessagesCreateForumTopic(ctx, &tg.MessagesCreateForumTopicRequest{
			Peer:     dst.Peer,
			Title:    title,
			RandomID: deterministicRandomID("ascapt", t.ID.Hex(), normKey),
		})
	})
	if err != nil && botAPI != nil && api != botAPI {
		// Fallback to bot API if userbot lacks Manage Topics right
		created, err = utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
			return botAPI.MessagesCreateForumTopic(ctx, &tg.MessagesCreateForumTopicRequest{
				Peer:     dst.Peer,
				Title:    title,
				RandomID: deterministicRandomID("ascapt", t.ID.Hex(), normKey),
			})
		})
	}
	if err != nil {
		return 0, fmt.Errorf("caption topic '%s' create fail: %w", title, err)
	}
	id := asMsgIDFromUpdates(created)
	if id <= 0 {
		return 0, fmt.Errorf("caption topic '%s' cha id milala nahi", title)
	}
	_ = db.AutoSyncCaptionTopicPut(t.ID, normKey, title, id)
	return id, nil
}
