// Package assets embeds the repository's brand files.
package assets

import _ "embed"

// LogoSVG is the AgentPassage logo, also served as the dashboard favicon.
//
//go:embed logo.svg
var LogoSVG []byte
