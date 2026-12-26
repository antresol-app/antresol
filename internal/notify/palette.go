package notify

// The colours of the server's own HTML: the letters and the small pages their
// links open. Mail clients know no CSS variables, so the web's tokens
// (web/src/design/tokens.css) cannot be used; these are their light
// counterparts, and the only place the server writes a colour (the web
// design check reads the Go files for that).
const (
	ColorText      = "#1d1d1f"
	ColorTextMuted = "#6e6e73"
	ColorPage      = "#f5f5f7"
	ColorCard      = "#ffffff"
	ColorLink      = "#0066cc"
	ColorButton    = "#0071e3"
	ColorOnButton  = "#fff"
	// the dark page of a letter's link
	ColorDarkPage      = "#000"
	ColorDarkText      = "#f5f5f7"
	ColorDarkTextMuted = "#a1a1a6"
)
