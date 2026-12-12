package chat

import (
	"testing"

	"github.com/iamcheyan/hoshi/internal/pimsg"
)

func TestWithoutRequestImagesKeepsDifferentPiPlaceholders(t *testing.T) {
	image := pimsg.Content{Type: pimsg.BlockImage, Data: "aW1hZ2U=", MimeType: "image/png"}
	user := pimsg.UserMessage("look", []pimsg.Content{image}, 1)
	tool := pimsg.Message{Role: pimsg.RoleToolResult, Timestamp: 2}
	tool.SetContentBlocks([]pimsg.Content{{Type: pimsg.BlockText, Text: "Read image file [image/png]"}, image})
	got := withoutRequestImages(Request{ImageUnsupported: true, Context: []pimsg.Message{user, tool}})
	userBlocks, toolBlocks := got.Context[0].ContentBlocks(), got.Context[1].ContentBlocks()
	if len(userBlocks) != 2 || userBlocks[0].Text != "look" || userBlocks[1].Text != "(image omitted: model does not support images)" {
		t.Fatalf("user image placeholder: %+v", userBlocks)
	}
	if len(toolBlocks) != 2 || toolBlocks[1].Text != "(tool image omitted: model does not support images)" {
		t.Fatalf("tool image placeholder: %+v", toolBlocks)
	}
	if len(user.ContentBlocks()) != 2 || len(tool.ContentBlocks()) != 2 {
		t.Fatal("request preparation mutated the stored context")
	}
}
