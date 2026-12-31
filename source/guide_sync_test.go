package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The guide is embedded from source/guide; these copies must stay identical
// to the real docs so `ahoy guide` never ships stale text.
func TestGuideEmbeddedDocsMatchRepository(t *testing.T) {
	have := map[string]bool{}
	for _, topic := range guideTopics {
		have[topic.File] = true
		embedded, err := guideContent(topic.File)
		if err != nil {
			t.Errorf("embedded guide/%s: %v", topic.File, err)
			continue
		}
		var canonical string
		if topic.File == "llms.txt" {
			canonical = filepath.Join("..", "..", "llms.txt")
		} else {
			canonical = filepath.Join("..", "docs", topic.File)
		}
		data, err := os.ReadFile(canonical)
		if err != nil {
			t.Errorf("missing canonical doc %s for topic %s: %v", canonical, topic.Name, err)
			continue
		}
		if embedded != string(data) {
			t.Errorf("source/guide/%s is stale; copy %s over it", topic.File, canonical)
		}
	}
	entries, err := os.ReadDir(filepath.Join("..", "docs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		if !have[e.Name()] {
			t.Errorf("docs/%s has no guide topic; add it to guideTopics and copy it into source/guide", e.Name())
		}
	}
	if len(guideTopics) == 0 || !strings.Contains(guideTopicNames(), "quickstart") {
		t.Fatalf("guide topics not registered: %s", guideTopicNames())
	}
}
