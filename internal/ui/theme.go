package ui

import (
	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// Colours, each with a variant for light terminals.
var (
	colText   = lipgloss.AdaptiveColor{Light: "#1f2335", Dark: "#c8d3f5"}
	colMuted  = lipgloss.AdaptiveColor{Light: "#5c6383", Dark: "#7a83b8"}
	colFaint  = lipgloss.AdaptiveColor{Light: "#a8aecb", Dark: "#3b4261"}
	colAccent = lipgloss.AdaptiveColor{Light: "#7847bd", Dark: "#c099ff"}
	colCyan   = lipgloss.AdaptiveColor{Light: "#007197", Dark: "#86e1fc"}
	colSun    = lipgloss.AdaptiveColor{Light: "#b15c00", Dark: "#ffc777"}
	colOK     = lipgloss.AdaptiveColor{Light: "#387068", Dark: "#4fd6be"}
	colWarn   = lipgloss.AdaptiveColor{Light: "#8c6c3e", Dark: "#ffc777"}
	colDown   = lipgloss.AdaptiveColor{Light: "#c53b53", Dark: "#ff757f"}
	colBorder = lipgloss.AdaptiveColor{Light: "#a8aecb", Dark: "#3b4261"}
	colOrbit  = lipgloss.AdaptiveColor{Light: "#b9acd9", Dark: "#4a4f80"}
	colBadge  = lipgloss.AdaptiveColor{Light: "#ffffff", Dark: "#1b1d2b"}
)

// colSelBg has its own 256-colour value, because the nearest match is a loud
// teal.
var colSelBg = lipgloss.CompleteAdaptiveColor{
	Light: lipgloss.CompleteColor{TrueColor: "#d0d5e3", ANSI256: "254", ANSI: "7"},
	Dark:  lipgloss.CompleteColor{TrueColor: "#2f334d", ANSI256: "237", ANSI: "8"},
}

var (
	sText   = lipgloss.NewStyle().Foreground(colText)
	sMuted  = lipgloss.NewStyle().Foreground(colMuted)
	sFaint  = lipgloss.NewStyle().Foreground(colFaint)
	sAccent = lipgloss.NewStyle().Foreground(colAccent)
	sCyan   = lipgloss.NewStyle().Foreground(colCyan)
	sSun    = lipgloss.NewStyle().Foreground(colSun)
	sOK     = lipgloss.NewStyle().Foreground(colOK)
	sWarn   = lipgloss.NewStyle().Foreground(colWarn)
	sDown   = lipgloss.NewStyle().Foreground(colDown)
	sBorder = lipgloss.NewStyle().Foreground(colBorder)
	sOrbit  = lipgloss.NewStyle().Foreground(colOrbit)
	sBold   = lipgloss.NewStyle().Bold(true)

	sKey = lipgloss.NewStyle().Foreground(colCyan).Bold(true)

	sBadgeDanger = lipgloss.NewStyle().Foreground(colBadge).Background(colDown).Bold(true).Padding(0, 1)
	sBadgeWarn   = lipgloss.NewStyle().Foreground(colBadge).Background(colWarn).Bold(true).Padding(0, 1)
	sBadgeCalm   = lipgloss.NewStyle().Foreground(colBadge).Background(colAccent).Bold(true).Padding(0, 1)
)

// Health glyphs differ in shape as well as colour, so the screen still works
// without colour.
const (
	glyphOK      = "●"
	glyphWarn    = "◐"
	glyphDown    = "✸"
	glyphUnknown = "○"
)

// Symbols for two planets, used in lists that point at a VM or a node. Every
// glyph here is one column wide in common fonts. Emoji ones like ☄ and ⚠ would
// break the alignment.
const (
	iconVMs   = "♃"
	iconNodes = "♄"
)

func healthStyle(h provider.Health) lipgloss.Style {
	switch h {
	case provider.HealthOK:
		return sOK
	case provider.HealthWarning:
		return sWarn
	case provider.HealthDown:
		return sDown
	default:
		return sMuted
	}
}

func healthGlyph(h provider.Health) string {
	switch h {
	case provider.HealthOK:
		return glyphOK
	case provider.HealthWarning:
		return glyphWarn
	case provider.HealthDown:
		return glyphDown
	default:
		return glyphUnknown
	}
}

func severityHealth(s provider.Severity) provider.Health {
	switch s {
	case provider.SeverityCritical:
		return provider.HealthDown
	case provider.SeverityWarning:
		return provider.HealthWarning
	default:
		return provider.HealthUnknown
	}
}
