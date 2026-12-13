package ui

import (
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/domain"
)

// SidebarPanel renders the collapsible session history and FTS5 cross-session search sidebar.
func SidebarPanel(ctrl *app.Controller) {
	st := ctrl.State

	ui.Watch(st.SearchQuery.Get, func(q, prev string) {
		if q != prev {
			ctrl.SearchHistory(q)
		}
	})

	ui.Column().Style(sidebarStyle).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("历史记录").Style(s.FontSize(13), s.FontWeight(s.Semibold))
			ui.Button("+ 新建").
				Label("新建会话").
				Disabled(func() bool { return st.Recording.Get() || st.Starting.Get() }).
				Style(s.Padding(3, 8), s.FontSize(11.5), s.Radius(6)).
				OnClick(ctrl.NewSession)
		})

		ui.SearchField(st.SearchQuery).
			Placeholder("全文搜索历史字幕...").
			Label("全局搜索历史").
			Style(s.Width(s.Fill))

		ui.Show(func() bool { return strings.TrimSpace(st.SearchQuery.Get()) != "" }, func() {
			searchResultsView(ctrl)
		}, func() {
			historySessionsView(ctrl)
		})
	})
}

func searchResultsView(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Gap(6), s.Overflow(s.Clip)).Children(func() {
		ui.Text(func() string {
			if st.Searching.Get() {
				return "正在搜索..."
			}
			n := len(st.SearchResults.Get())
			if n == 0 {
				return "未找到匹配的历史字幕"
			}
			return fmt.Sprintf("找到 %d 条匹配", n)
		}).Style(mutedMetaStyle)

		ui.List(st.SearchResults, func(hit domain.SearchHit) string {
			return hit.SessionID + "|" + hit.SegmentID
		}, func(hit domain.SearchHit, _ ui.ListRow) {
			searchHitCard(ctrl, hit)
		}).
			EstimatedRowHeight(74).
			Label("搜索结果列表").
			Style(s.Grow(1), s.Width(s.Fill))
	})
}

func searchHitCard(ctrl *app.Controller, hit domain.SearchHit) {
	accent := OtherAccent
	if hit.Speaker == domain.SpeakerMe {
		accent = MeAccent
	}
	ui.Column().Style(s.Width(s.Fill), s.Padding(3, 0)).Children(func() {
		ui.Column().
			Style(
				s.Width(s.Fill),
				s.Padding(8, 10),
				s.Radius(8),
				s.Gap(3),
				s.Cursor(s.CursorPointer),
				s.Background(s.Palette.Surface),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.Border),
				s.Hover(s.Background(s.Palette.SurfaceHover)),
			).
			Role(ui.RoleButton).
			Focusable().
			Label("搜索命中 " + hit.SessionTitle).
			OnClick(func() { ctrl.OpenSession(hit.SessionID, hit.SegmentID) }).
			Children(func() {
				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
					ui.Text(hit.SessionTitle).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.Ellipsis("end"), s.MaxLines(1), s.Grow(1))
					ui.Text(hit.Speaker.Label()).Style(s.FontSize(10.5), s.TextColor(accent), s.NoShrink(true))
				})
				ui.Text(hit.Snippet).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.MaxLines(2), s.Ellipsis("end"))
				ui.Text(formatMsOffset(hit.StartMs)).Style(s.FontSize(10.5), s.TextColor(s.Palette.TextMuted))
			})
	})
}

func historySessionsView(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Gap(6), s.Overflow(s.Clip)).Children(func() {
		ui.Show(func() bool { return len(st.Sessions.Get()) == 0 }, func() {
			ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(12)).Children(func() {
				ui.Text("暂无历史会话，开始转录或插入演示后将自动保存。").Style(mutedTextStyle, s.TextAlign(s.Center))
			})
		}, func() {
			ui.List(st.Sessions, func(sess domain.SessionSummary) string {
				return sess.ID
			}, func(sess domain.SessionSummary, _ ui.ListRow) {
				historySessionCard(ctrl, sess)
			}).
				EstimatedRowHeight(74).
				Label("历史会话列表").
				Style(s.Grow(1), s.Width(s.Fill))
		})
	})
}

func historySessionCard(ctrl *app.Controller, sess domain.SessionSummary) {
	st := ctrl.State
	meta := fmt.Sprintf("%s · %s · %d 句",
		sess.UpdatedAt.Format("01-02 15:04"),
		formatDuration(time.Duration(sess.DurationMs)*time.Millisecond),
		sess.SegmentCount,
	)

	ui.Column().Style(s.Width(s.Fill), s.Padding(3, 0)).Children(func() {
		ui.Row().Group().Style(
			sidebarCardStyle,
			s.Dynamic(func() s.Attr {
				if st.SessionID.Get() == sess.ID {
					return s.Of(s.BorderColor(s.Palette.Accent), s.Background(MeTint))
				}
				return s.Attr{}
			}),
		).Children(func() {
			ui.Column().
				Style(s.Grow(1), s.Gap(3), s.Cursor(s.CursorPointer)).
				Role(ui.RoleButton).
				Focusable().
				Label("打开会话 " + sess.Title).
				OnClick(func() { ctrl.OpenSession(sess.ID, "") }).
				Children(func() {
					ui.Text(sess.Title).Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.Ellipsis("end"), s.MaxLines(1))
					ui.Text(meta).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))
					if sess.Preview != "" {
						ui.Text(sess.Preview).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted), s.Ellipsis("end"), s.MaxLines(1))
					}
				})

			ui.Button("删除").
				Label("删除会话 " + sess.Title).
				Disabled(func() bool {
					return (st.Recording.Get() || st.Starting.Get()) && st.SessionID.Get() == sess.ID
				}).
				Style(sidebarDeleteBtnStyle).
				OnClick(func() { ctrl.DeleteSession(sess.ID) })
		})
	})
}
