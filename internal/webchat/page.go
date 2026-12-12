package webchat

import _ "embed"

// The browser chat page ships with the binary. It is a default Hoshi feature,
// not an optional plugin, so `hoshi --web` works on a fresh install.
//
//go:embed page.html
var page string
