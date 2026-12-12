package main

// themeLabel names a palette in the interface language for menus.
func (a *app) themeLabel(name string) string {
	switch name {
	case "blue":
		return a.tr("蓝色 · 参考 Vim blue", "Blue · modeled on Vim blue", "ブルー · Vim blue 準拠")
	case "default":
		return a.tr("默认", "Default", "既定")
	}
	return name
}
