package webchat

import (
	"strings"
	"testing"
)

func TestRenderMarkdownSupportsCommonFormattingAndEscapesRawHTML(t *testing.T) {
	rendered := renderMarkdown("## Heading\n\n- first\n- **second**\n\n`code`\n\n<script>unsafe()</script>")
	for _, want := range []string{"<h2>Heading</h2>", "<li>first</li>", "<strong>second</strong>", "<code>code</code>"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("markdown output missing %q: %s", want, rendered)
		}
	}
	if strings.Contains(rendered, "<script>") {
		t.Fatalf("raw HTML was rendered unsafely: %s", rendered)
	}
}
