package ui

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/reflow/truncate"
)

func truncStr(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return truncate.StringWithTail(s, uint(w), "…")
}

// omp / Tokyo-Night-inspired refined adaptive color palette.
var (
	cAccent   = lipgloss.AdaptiveColor{Light: "#6D28D9", Dark: "#BB9AF7"} // violet (LOOP)
	cAccent2  = lipgloss.AdaptiveColor{Light: "#0E7490", Dark: "#7DCFFF"} // cyan (DIRECT / info)
	cBlue     = lipgloss.AdaptiveColor{Light: "#1D4ED8", Dark: "#7AA2F7"} // brand blue
	cGreen    = lipgloss.AdaptiveColor{Light: "#15803D", Dark: "#9ECE6A"} // green (ASK / ok)
	cRed      = lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F7768E"} // rose red
	cYellow   = lipgloss.AdaptiveColor{Light: "#A16207", Dark: "#E0AF68"} // warm amber
	cDim      = lipgloss.AdaptiveColor{Light: "#6B7280", Dark: "#565F89"} // muted slate
	cFaint    = lipgloss.AdaptiveColor{Light: "#CBD5E1", Dark: "#2F3549"} // hairline / borders
	cBarBg    = lipgloss.AdaptiveColor{Light: "#E5E7EB", Dark: "#16161E"} // omp bottom powerline bg
	cUserBg   = lipgloss.AdaptiveColor{Light: "#F3F4F6", Dark: "#1A1B26"} // subtle user card tint
	cText     = lipgloss.AdaptiveColor{Light: "#111827", Dark: "#C0CAF5"} // crisp foreground
	cPillText = lipgloss.Color("#15161E")

	sLogo        = lipgloss.NewStyle().Bold(true).Foreground(cBlue)
	sBar         = lipgloss.NewStyle().Background(cBarBg).Foreground(cText)
	sBarDim      = lipgloss.NewStyle().Background(cBarBg).Foreground(cDim)
	sBarSep      = lipgloss.NewStyle().Background(cBarBg).Foreground(cFaint)
	sPhaseOn     = lipgloss.NewStyle().Bold(true).Foreground(cAccent2)
	sPhaseOff    = lipgloss.NewStyle().Foreground(cDim)
	sTabOn       = lipgloss.NewStyle().Bold(true).Foreground(cText).Background(cFaint).Padding(0, 1)
	sTabOff      = lipgloss.NewStyle().Foreground(cDim).Padding(0, 1)
	sDim         = lipgloss.NewStyle().Foreground(cDim)
	sFaint       = lipgloss.NewStyle().Foreground(cFaint)
	sOK          = lipgloss.NewStyle().Foreground(cGreen).Bold(true)
	sFail        = lipgloss.NewStyle().Foreground(cRed).Bold(true)
	sWarn        = lipgloss.NewStyle().Foreground(cYellow)
	sInfo        = lipgloss.NewStyle().Foreground(cAccent2)
	sBold        = lipgloss.NewStyle().Bold(true).Foreground(cText)
	sAccent      = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	sUser        = lipgloss.NewStyle().Background(cUserBg).Foreground(cText).BorderStyle(lipgloss.ThickBorder()).BorderLeft(true).BorderForeground(cAccent).Padding(0, 1)
	sModeLoop    = lipgloss.NewStyle().Bold(true).Foreground(cPillText).Background(cAccent).Padding(0, 1)
	sModeDirect  = lipgloss.NewStyle().Bold(true).Foreground(cPillText).Background(cAccent2).Padding(0, 1)
	sModeAsk     = lipgloss.NewStyle().Bold(true).Foreground(cPillText).Background(cGreen).Padding(0, 1)
	sApproval    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cYellow).Padding(0, 1)
	sKey         = lipgloss.NewStyle().Bold(true).Foreground(cPillText).Background(cYellow).Padding(0, 1)
	sPicker      = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cBlue).Padding(0, 1)
	sWelcomeCard = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cFaint).Padding(0, 1)
	sSel         = lipgloss.NewStyle().Foreground(cAccent2).Bold(true)
)
