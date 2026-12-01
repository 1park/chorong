// Package emacs embeds the Emacs frontend for decide.
package emacs

import _ "embed"

// Source is the embedded decide.el Emacs package source.
//
//go:embed decide.el
var Source string
