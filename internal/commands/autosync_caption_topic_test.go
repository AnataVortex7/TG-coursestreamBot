package commands

import "testing"

func TestExtractCaptionTopic(t *testing.T) {
	sample := `Index: 711

Title: 21

Topic: Mains Practice Batch 2026

Subject: Home

Batch: 🚀 ACHIEVERS BATCH 9.0

Extracted by: Unknown`

	tests := []struct {
		name      string
		caption   string
		field     string
		maxWords  int
		wantTitle string
		wantKey   string
	}{
		{
			name:      "Topic full line",
			caption:   sample,
			field:     "Topic",
			maxWords:  0,
			wantTitle: "Mains Practice Batch 2026",
			wantKey:   "mains practice batch 2026",
		},
		{
			name:      "Topic 2 words",
			caption:   sample,
			field:     "Topic",
			maxWords:  2,
			wantTitle: "Mains Practice",
			wantKey:   "mains practice",
		},
		{
			name:      "Index full line",
			caption:   sample,
			field:     "Index",
			maxWords:  0,
			wantTitle: "711",
			wantKey:   "711",
		},
		{
			name:      "Subject case insensitive",
			caption:   sample,
			field:     "subject:",
			maxWords:  0,
			wantTitle: "Home",
			wantKey:   "home",
		},
		{
			name:      "Batch with emoji",
			caption:   sample,
			field:     "Batch",
			maxWords:  0,
			wantTitle: "🚀 ACHIEVERS BATCH 9.0",
			wantKey:   "🚀 achievers batch 9.0",
		},
		{
			name:      "Markdown and emoji prefix",
			caption:   "📌 **Topic:**   Polity   Revision   2026  ",
			field:     "Topic",
			maxWords:  0,
			wantTitle: "Polity Revision 2026",
			wantKey:   "polity revision 2026",
		},
		{
			name:      "No false prefix match",
			caption:   "TopicsList: Something\nTopic: Real Topic",
			field:     "Topic",
			maxWords:  0,
			wantTitle: "Real Topic",
			wantKey:   "real topic",
		},
		{
			name:      "Marathi keyword",
			caption:   "विषय: राज्यशास्त्र 2026\nटॉपिक: मूलभूत हक्क",
			field:     "विषय",
			maxWords:  0,
			wantTitle: "राज्यशास्त्र 2026",
			wantKey:   "राज्यशास्त्र 2026",
		},
		{
			name:      "Missing field returns empty",
			caption:   sample,
			field:     "Chapter",
			maxWords:  0,
			wantTitle: "",
			wantKey:   "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotTitle, gotKey := asExtractCaptionTopic(tc.caption, tc.field, tc.maxWords)
			if gotTitle != tc.wantTitle || gotKey != tc.wantKey {
				t.Fatalf("got (%q, %q), want (%q, %q)", gotTitle, gotKey, tc.wantTitle, tc.wantKey)
			}
		})
	}
}
