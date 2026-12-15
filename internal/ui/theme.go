package ui

import (
	"fmt"
	"time"

	s "github.com/egoist/mygo/style"
)

var (
	// Semantic speaker & live recording colors
	OtherAccent  = s.Hex("#0D9488")
	OtherTint    = s.RGBA(13, 148, 136, 0.12)
	MeAccent     = s.Hex("#4F46E5")
	MeTint       = s.RGBA(79, 70, 229, 0.11)
	MeCardBg     = s.LightDark(s.RGBA(79, 70, 229, 0.055), s.RGBA(129, 140, 248, 0.09))
	MeCardHover  = s.LightDark(s.RGBA(79, 70, 229, 0.095), s.RGBA(129, 140, 248, 0.14))
	MeCardBorder = s.LightDark(s.RGBA(79, 70, 229, 0.14), s.RGBA(129, 140, 248, 0.20))
	LiveRed      = s.Hex("#EF4444")
	LiveRedHover = s.Hex("#DC2626")
	LiveRedTint  = s.RGBA(239, 68, 68, 0.14)

	// Shared layout and typography styles
	ghostBtnStyle = s.Of(
		s.Padding(5, 10),
		s.Radius(7),
		s.Cursor(s.CursorPointer),
		s.FontSize(12.5),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	)

	iconBtnStyle = s.Of(
		s.Padding(5, 8),
		s.Radius(7),
		s.Cursor(s.CursorPointer),
		s.FontSize(13),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	)

	filterGroupStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Gap(2),
		s.Padding(2),
		s.Radius(8),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
	)

	filterPillBase = s.Of(
		s.Padding(3, 9),
		s.Radius(6),
		s.FontSize(12),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)

	sidebarStyle = s.Of(
		s.Width(264),
		s.Height(s.Fill),
		s.NoShrink(true),
		s.Padding(12),
		s.Gap(10),
		s.BorderWidth(0, 1, 0, 0),
		s.BorderColor(s.Palette.Border),
		s.Background(s.RGBA(127, 127, 127, 0.04)),
		s.Overflow(s.Clip),
	)

	sidebarCardStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Width(s.Fill),
		s.Padding(9, 10),
		s.Radius(9),
		s.Gap(6),
		s.Align(s.Start),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Background(s.Palette.Surface),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)

	sidebarDeleteBtnStyle = s.Of(
		s.Padding(2, 6),
		s.Radius(5),
		s.FontSize(11),
		s.BorderWidth(0),
		s.Background(s.Transparent),
		s.TextColor(s.Palette.Danger),
		s.Opacity(0),
		s.GroupHover(s.Opacity(1)),
		s.FocusVisible(s.Opacity(1)),
		s.NoShrink(true),
	)

	findBarWrapStyle = s.Of(
		s.Width(s.Fill),
		s.Padding(6, 24),
		s.BorderWidth(0, 0, 1, 0),
		s.BorderColor(s.Palette.Border),
		s.NoShrink(true),
	)

	emptyWrapStyle = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(32),
		s.Gap(12),
	)

	emptyTitleStyle = s.Of(
		s.FontSize(22),
		s.FontWeight(s.Semibold),
		s.TextColor(s.Palette.Text),
	)

	emptyDescStyle = s.Of(
		s.FontSize(13.5),
		s.TextColor(s.Palette.TextMuted),
		s.TextAlign(s.Center),
		s.MaxWidth(440),
		s.LineHeight(1.55),
	)

	emptyChipStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(5, 11),
		s.Radius(99),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.FontSize(12),
	)

	segmentCardStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Width(s.Fill),
		s.MaxWidth(760),
		s.Gap(12),
		s.Padding(10, 14),
		s.Radius(10),
		s.BorderWidth(1),
		s.BorderColor(s.Transparent),
		s.Align(s.Stretch),
	)

	originalTextStyle = s.Of(
		s.FontSize(15),
		s.LineHeight(1.55),
		s.TextColor(s.Palette.Text),
	)

	translationTextStyle = s.Of(
		s.FontSize(13.5),
		s.LineHeight(1.5),
		s.TextColor(s.Palette.TextMuted),
	)

	mutedMetaStyle = s.Of(
		s.FontSize(11.5),
		s.TextColor(s.Palette.TextMuted),
	)

	langTagStyle = s.Of(
		s.FontSize(10.5),
		s.Padding(1, 5),
		s.Radius(4),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.TextColor(s.Palette.TextMuted),
	)

	copyBtnStyle = s.Of(
		s.Padding(2, 8),
		s.Radius(6),
		s.FontSize(11.5),
		s.Cursor(s.CursorPointer),
		s.Opacity(0),
		s.GroupHover(s.Opacity(1)),
		s.FocusVisible(s.Opacity(1)),
	)

	interimCardStyle = s.Of(
		s.Width(s.Fill),
		s.MaxWidth(760),
		s.Padding(9, 14),
		s.Gap(6),
		s.Radius(10),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
	)

	scrollBottomBtnStyle = s.Of(
		s.Position(s.Absolute),
		s.Right(24),
		s.Bottom(12),
		s.Padding(6, 12),
		s.Radius(99),
		s.FontSize(12),
		s.Shadow(s.BoxShadow{Y: 4, Blur: 14, Color: s.RGBA(0, 0, 0, 0.16)}),
	)

	dockOuterStyle = s.Of(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Padding(6, 20, 16, 20),
		s.NoShrink(true),
	)

	dockCapsuleStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(7, 11),
		s.Radius(20),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 8, Blur: 24, Color: s.RGBA(0, 0, 0, 0.14)}),
	)

	dockDividerStyle = s.Of(
		s.Width(1),
		s.Height(22),
		s.Background(s.Palette.Border),
	)

	channelChipStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(5, 9),
		s.Radius(12),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	)

	pickerBtnStyle = s.Of(
		s.Padding(4, 7),
		s.Radius(8),
		s.FontSize(11.5),
		s.BorderWidth(0),
		s.Background(s.Transparent),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)

	popoverMenuStyle = s.Of(
		s.MinWidth(230),
		s.MaxWidth(320),
		s.Padding(6),
		s.Gap(2),
	)

	popoverItemStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(8),
		s.Padding(7, 10),
		s.Radius(6),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)

	dialogPanelStyle = s.Of(
		s.Width(520),
		s.MaxWidth(560),
		s.Padding(18),
		s.Gap(10),
		s.Radius(12),
	)

	dialogTitleStyle = s.Of(
		s.FontSize(17),
		s.FontWeight(s.Semibold),
	)

	fieldLabelStyle = s.Of(
		s.FontSize(12),
		s.FontWeight(s.Medium),
		s.TextColor(s.Palette.TextMuted),
	)

	mutedTextStyle = s.Of(
		s.FontSize(12.5),
		s.TextColor(s.Palette.TextMuted),
		s.LineHeight(1.5),
	)

	// Compact floating caption mode styles
	compactBarBtnStyle = s.Of(
		s.Padding(3, 8),
		s.Radius(6),
		s.Cursor(s.CursorPointer),
		s.FontSize(11.5),
		s.TextColor(s.Palette.Text),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	)

	compactCaptionWrapStyle = s.Of(
		s.Grow(1),
		s.Width(s.Fill),
		s.Padding(6, 14),
		s.Gap(5),
		s.Overflow(s.Clip),
		s.Justify(s.End),
	)

	compactFooterStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 12),
		s.BorderWidth(1, 0, 0, 0),
		s.BorderColor(s.Palette.Border),
		s.NoShrink(true),
	)
)

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSec := int(d.Seconds())
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	sec := totalSec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%02d:%02d", m, sec)
}

func formatMsOffset(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	return formatDuration(time.Duration(ms) * time.Millisecond)
}
