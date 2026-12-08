package terminal

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFileChoicesAndSelection(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"sample.go", "日本語 file.txt", ".hidden", "bad\nname"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	query := dir + string(filepath.Separator)
	choices, err := fileChoices(query)
	want := []string{query + "sample.go", query + "sub/", query + "日本語 file.txt"}
	if err != nil || !reflect.DeepEqual(choices, want) {
		t.Fatalf("choices=%q err=%v", choices, err)
	}
	for _, tc := range []struct {
		keys, want string
		selected   bool
	}{
		{query + "SAMPLE\r", query + "sample.go", true},
		{query + ".h\r", query + ".hidden", true},
		{query + "sub/\x1b", query + "sub/", false},
		{"\x1b[200~" + query + "日本語 file.txt\x1b[201~\r", query + "日本語 file.txt", true},
	} {
		e := &Editor{input: input{r: bufio.NewReader(strings.NewReader(tc.keys))}}
		var out bytes.Buffer
		got, selected, err := e.pickFile(&screen{out: &out})
		if err != nil || got != tc.want || selected != tc.selected {
			t.Errorf("got=%q selected=%v err=%v", got, selected, err)
		}
	}
}

func TestFileDraftRoundtripAndBoundary(t *testing.T) {
	file := &FilePart{Name: "code.go", Text: "\tcode\n"}
	d := newDraft([]Part{{Text: "review "}, {File: file}})
	if !d.atBoundary() || len(d.parts()) != 2 || d.parts()[1].File != file {
		t.Fatal("file lost")
	}
	d.remove(d.pos - 1)
	if len(d.parts()) != 1 || d.parts()[0].Text != "review " {
		t.Fatal("atomic deletion failed")
	}
	d.insertText("user")
	if d.atBoundary() {
		t.Fatal("email would open picker")
	}
	d.insertText("@example.com")
	if d.parts()[0].Text != "review user@example.com" {
		t.Fatal("email changed")
	}
}
