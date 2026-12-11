package terminal

import "testing"

func TestChecklistSpaceTogglesCurrentItem(t *testing.T) {
	selected := []bool{false, true}
	toggleChecklistItem(selected, 0)
	toggleChecklistItem(selected, 1)
	if !selected[0] || selected[1] {
		t.Fatalf("space toggles did not invert checks: %v", selected)
	}
	toggleChecklistItem(selected, 4)
	if !selected[0] || selected[1] {
		t.Fatalf("out-of-range toggle changed selection: %v", selected)
	}
}
