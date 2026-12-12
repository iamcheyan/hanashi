package theme

import (
	"reflect"
	"testing"
)

func TestNamesAndLookup(t *testing.T) {
	names := Names()
	if len(names) < 2 || names[0] != "default" {
		t.Fatalf("names = %v", names)
	}
	if got, ok := Lookup("  BLUE "); !ok || got.Name != "blue" {
		t.Fatalf("lookup blue = %+v, %v", got, ok)
	}
	if got, ok := Lookup("missing"); ok || got.Name != "default" {
		t.Fatalf("unknown lookup = %+v, %v", got, ok)
	}
	want := Names()
	if !reflect.DeepEqual(want, Names()) {
		t.Fatal("Names must be stable")
	}
}

func TestSetSwitchesCurrentTheme(t *testing.T) {
	t.Cleanup(func() { Set("default") })
	if !Set("blue") || Current().Name != "blue" {
		t.Fatalf("set blue failed: %+v", Current())
	}
	if Set("nope") || Current().Name != "blue" {
		t.Fatal("unknown theme changed the active palette")
	}
	SetTheme(Default())
	if Current().Name != "default" {
		t.Fatal("SetTheme did not apply")
	}
}

func TestThemesFillEveryRole(t *testing.T) {
	for _, factory := range []func() Theme{Default, Blue} {
		pal := factory()
		check := func(name, value string) {
			if value == "" {
				t.Errorf("%s: %s is empty", pal.Name, name)
			}
		}
		check("Prompt", pal.Prompt)
		check("Accent", pal.Accent)
		check("Info", pal.Info)
		check("Muted", pal.Muted)
		check("Success", pal.Success)
		check("Error", pal.Error)
		check("Warning", pal.Warning)
		check("Tool", pal.Tool)
		check("ToolAccent", pal.ToolAccent)
		check("MarkdownMuted", pal.MarkdownMuted)
		check("MarkdownMarker", pal.MarkdownMarker)
		check("MarkdownHeading", pal.MarkdownHeading)
		check("MarkdownLink", pal.MarkdownLink)
		check("MarkdownCode", pal.MarkdownCode)
		check("MarkdownString", pal.MarkdownString)
		check("DiffAdded", pal.DiffAdded)
		check("DiffRemoved", pal.DiffRemoved)
		check("DiffContext", pal.DiffContext)
		check("FocusBG", pal.FocusBG)
		check("NoticeFG", pal.NoticeFG)
		check("NoticeBG", pal.NoticeBG)
	}
}

func TestBlueIsBlueAndKeepsDefaultIntact(t *testing.T) {
	blue := Blue()
	if blue.Prompt == Default().Prompt || blue.Accent == Default().Accent || blue.FooterBG == "" {
		t.Fatalf("blue must differ from the default chrome: %+v", blue)
	}
	if Default().FooterBG != "" {
		t.Fatal("default theme must not paint a status bar background")
	}
	if blue.DiffAdded == "" || blue.DiffAdded == Default().DiffAdded {
		t.Fatal("blue should use its own diff colors")
	}
}
