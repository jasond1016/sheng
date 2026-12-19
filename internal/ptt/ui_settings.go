package ptt

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"sheng/internal/domain"
)

var (
	settingsWrapStyle = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(16, 20),
		s.Gap(12),
	)

	settingsTitleStyle = s.Of(
		s.FontSize(17),
		s.FontWeight(s.Semibold),
		s.TextColor(s.Palette.Text),
	)

	settingsSubtitleStyle = s.Of(
		s.FontSize(12),
		s.TextColor(s.Palette.TextMuted),
	)

	sectionCardStyle = s.Of(
		s.Width(s.Fill),
		s.Padding(12, 14),
		s.Gap(10),
		s.Radius(10),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Background(s.Palette.Surface),
	)

	sectionTitleStyle = s.Of(
		s.FontSize(13),
		s.FontWeight(s.Semibold),
		s.TextColor(s.Palette.Text),
	)

	fieldLabelStyle = s.Of(
		s.FontSize(12),
		s.FontWeight(s.Medium),
		s.TextColor(s.Palette.TextMuted),
	)

	mutedNoteStyle = s.Of(
		s.FontSize(11.5),
		s.TextColor(s.Palette.TextMuted),
	)

	primaryKeyChoices   = PrimaryKeyOptions()
	secondaryKeyChoices = SecondaryKeyOptions()
	defaultModeChoices  = []string{string(ModeDictate), string(ModeTranslate)}
	targetLangChoices   = []string{"zh-CN", "en", "ja", "ko"}
	pasteMethodChoices  = []string{string(PasteClipboardCtrlV), string(PasteUnicodeSendInput)}
	asrProviderChoices  = []string{
		string(domain.ASRProviderSenseVoice),
		string(domain.ASRProviderQwen3ASR),
		string(domain.ASRProviderCohereASR),
		string(domain.ASRProviderOpenAIHTTP),
	}
	asrLanguageChoices       = []string{"auto", "zh", "en", "ja", "ko"}
	asrTranscriptModeChoices = []string{"clean", "verbatim"}
	transProviderChoices     = []string{
		string(domain.TranslateProviderDisabled),
		string(domain.TranslateProviderIndexTranslate),
		string(domain.TranslateProviderHyMT3),
		string(domain.TranslateProviderOpenAI),
		string(domain.TranslateProviderHTTP),
	}
)

// SettingsView renders the standalone PTT configuration and optional main-app import window.
func SettingsView(vm *SettingsVM) {
	c := ui.Current()
	vibrant := c.Vibrancy()
	c.Root().Style(s.Dynamic(func() s.Attr {
		if vibrant.Get() {
			return s.Background(s.Transparent)
		}
		return s.Background(s.Palette.Background)
	}))

	ui.Watch(vm.ASRProvider.Get, func(next, prev string) {
		if prev != "" && next != prev && !vm.syncing.Load() {
			vm.ApplyASRProviderPreset(next)
		}
	})
	ui.Watch(vm.TransProvider.Get, func(next, prev string) {
		if prev != "" && next != prev && !vm.syncing.Load() {
			vm.ApplyTranslateProviderPreset(next)
		}
	})

	ui.Column().Style(settingsWrapStyle).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(func() {
			ui.Column().Style(s.Gap(2)).Children(func() {
				ui.Text("落字 · Sheng Key 设置").Style(settingsTitleStyle)
				ui.Text("独立运行，配置保存在 sheng-key/config.json；如需复用拾声 (Sheng Live) 配置可一键导入").Style(settingsSubtitleStyle)
			})
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(12), s.PaddingRight(4)).Children(func() {
			// Active status & quick import / test card
			ui.Column().Style(sectionCardStyle).Children(func() {
				ui.Text("当前配置概览").Style(sectionTitleStyle)
				ui.Text(vm.ConfigSummary).Style(s.FontSize(12.5), s.TextColor(s.Palette.Text), s.MaxLines(2))

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Button("从拾声 (Sheng Live) 导入配置").
						Disabled(vm.Testing).
						OnClick(func() {
							if vm.OnImportFromMain != nil {
								vm.OnImportFromMain()
							}
						})
					ui.Button("测试 ASR").
						Disabled(vm.Testing).
						OnClick(func() {
							if vm.OnTestASR != nil {
								vm.OnTestASR()
							}
						})
					ui.Button("测试翻译").
						Disabled(vm.Testing).
						OnClick(func() {
							if vm.OnTestTranslate != nil {
								vm.OnTestTranslate()
							}
						})
				})

				ui.Show(func() bool { return vm.StatusText.Get() != "" }, func() {
					ui.Text(vm.StatusText).Style(
						s.FontSize(12),
						s.MaxLines(3),
						s.Dynamic(func() s.Attr {
							if vm.Testing.Get() {
								return s.TextColor(s.Palette.TextMuted)
							}
							if vm.StatusOK.Get() {
								return s.TextColor(s.Palette.Success)
							}
							return s.TextColor(s.Palette.Danger)
						}),
					)
				})
			})

			// Hotkeys & Trigger behavior
			ui.Column().Style(sectionCardStyle).Children(func() {
				ui.Text("快捷键与触发行为").Style(sectionTitleStyle)

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("主热键（按住说话）").Style(fieldLabelStyle)
						ui.SelectNamed(vm.DictateKey, primaryKeyChoices, KeyLabel).
							Label("主热键").
							Style(s.Width(s.Fill))
					})
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("翻译热键（直达翻译上屏）").Style(fieldLabelStyle)
						ui.SelectNamed(vm.TranslateKey, secondaryKeyChoices, KeyLabel).
							Label("翻译热键").
							Style(s.Width(s.Fill))
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Text("主热键默认模式（也可在托盘菜单一键切换）").Style(fieldLabelStyle)
					ui.SelectNamed(vm.DefaultMode, defaultModeChoices, func(v string) string {
						return Mode(v).Label()
					}).Label("主热键默认模式").Style(s.Width(s.Fill))
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("短按防误触阈值").Style(fieldLabelStyle)
						ui.Text(func() string {
							return fmt.Sprintf("%.0f ms", vm.MinHoldMs.Get())
						}).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
					})
					ui.Slider(vm.MinHoldMs, 100, 1500).Label("短按防误触阈值").Style(s.Width(s.Fill))
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("单次最长录音保护").Style(fieldLabelStyle)
						ui.Text(func() string {
							return fmt.Sprintf("%.0f 秒", vm.MaxRecordSec.Get())
						}).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
					})
					ui.Slider(vm.MaxRecordSec, 10, 300).Label("单次最长录音保护").Style(s.Width(s.Fill))
				})

				ui.Text("录音或识别过程中按 Esc 可立即取消并丢弃本次听写。").Style(mutedNoteStyle)
			})

			// Standalone ASR Configuration
			ui.Column().Style(sectionCardStyle).Children(func() {
				ui.Text("语音识别服务 (ASR)").Style(sectionTitleStyle)

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("ASR 引擎").Style(fieldLabelStyle)
						ui.SelectNamed(vm.ASRProvider, asrProviderChoices, func(v string) string {
							return domain.ASRProvider(v).Label()
						}).Label("ASR 引擎").Style(s.Width(s.Fill))
					})
					ui.Column().Style(s.Width(140), s.Gap(4)).Children(func() {
						ui.Text("识别语言").Style(fieldLabelStyle)
						ui.SelectNamed(vm.ASRLanguage, asrLanguageChoices, func(v string) string {
							if v == "auto" {
								return "自动检测"
							}
							return v
						}).Label("识别语言").Style(s.Width(s.Fill))
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Text("HTTP 接口地址").Style(fieldLabelStyle)
					ui.TextInput(vm.ASREndpoint).
						Placeholder("http://127.0.0.1:50000/api/v1/asr").
						Label("ASR HTTP 接口地址").
						Style(s.Width(s.Fill))
				})

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("模型名称").Style(fieldLabelStyle)
						ui.TextInput(vm.ASRModel).Label("ASR 模型").Style(s.Width(s.Fill))
					})
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("API Key（本地服务可留空）").Style(fieldLabelStyle)
						ui.TextInput(vm.ASRAPIKey).Password(true).Label("ASR API Key").Style(s.Width(s.Fill))
					})
				})

				ui.Show(func() bool { return vm.ASRProvider.Get() == string(domain.ASRProviderCohereASR) }, func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Text("转录模式").Style(fieldLabelStyle)
						ui.SelectNamed(vm.ASRTranscriptMode, asrTranscriptModeChoices, func(v string) string {
							if v == "verbatim" {
								return "逐字模式 (verbatim · 保留原始口语停顿)"
							}
							return "顺滑模式 (clean · 自动去除口癖与重复，推荐)"
						}).Label("转录模式").Style(s.Width(s.Fill))
					})
				})
			})

			// Standalone Translation Configuration
			ui.Column().Style(sectionCardStyle).Children(func() {
				ui.Text("语音翻译服务").Style(sectionTitleStyle)

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("翻译服务").Style(fieldLabelStyle)
						ui.SelectNamed(vm.TransProvider, transProviderChoices, func(v string) string {
							return domain.TranslateProvider(v).Label()
						}).Label("翻译服务").Style(s.Width(s.Fill))
					})
					ui.Column().Style(s.Width(140), s.Gap(4)).Children(func() {
						ui.Text("目标语言").Style(fieldLabelStyle)
						ui.SelectNamed(vm.TransTargetLang, targetLangChoices, TargetLangLabel).
							Label("目标语言").
							Style(s.Width(s.Fill))
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Text("接口地址").Style(fieldLabelStyle)
					ui.TextInput(vm.TransEndpoint).
						Placeholder("http://127.0.0.1:8080/v1/chat/completions").
						Label("翻译接口地址").
						Style(s.Width(s.Fill))
				})

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("模型名称").Style(fieldLabelStyle)
						ui.TextInput(vm.TransModel).Label("翻译模型").Style(s.Width(s.Fill))
					})
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("API Key（本地服务可留空）").Style(fieldLabelStyle)
						ui.TextInput(vm.TransAPIKey).Password(true).Label("翻译 API Key").Style(s.Width(s.Fill))
					})
				})
			})

			// Microphone & Injection behavior
			ui.Column().Style(sectionCardStyle).Children(func() {
				ui.Text("麦克风与上屏方式").Style(sectionTitleStyle)

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(8), s.Align(s.End)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
						ui.Text("麦克风设备").Style(fieldLabelStyle)
						ui.SelectNamed(vm.MicDeviceID, func() []string {
							devs := vm.MicDevices.Get()
							ids := make([]string, 0, 1+len(devs))
							ids = append(ids, "")
							for _, d := range devs {
								if !d.IsSystem && d.ID != "" {
									ids = append(ids, d.ID)
								}
							}
							return ids
						}, func(id string) string {
							if id == "" {
								return "系统默认麦克风"
							}
							for _, d := range vm.MicDevices.Get() {
								if d.ID == id {
									if d.IsDefault {
										return d.Name + " (系统默认)"
									}
									return d.Name
								}
							}
							return id
						}).Label("麦克风设备").Style(s.Width(s.Fill))
					})
					ui.Button("刷新设备").OnClick(func() {
						if vm.OnRefreshDevices != nil {
							vm.OnRefreshDevices()
						}
					})
				})

				ui.Checkbox(vm.HighPass, "麦克风启用 80 Hz 高通滤波（减弱底噪与喷麦）")

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Text("文本上屏方式").Style(fieldLabelStyle)
					ui.SelectNamed(vm.PasteMethod, pasteMethodChoices, func(v string) string {
						return PasteMethod(v).Label()
					}).Label("文本上屏方式").Style(s.Width(s.Fill))
				})

				ui.Checkbox(vm.RestoreClipboard, "粘贴上屏后自动恢复原剪贴板内容")

				ui.Show(vm.RestoreClipboard, func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("剪贴板恢复延迟").Style(fieldLabelStyle)
							ui.Text(func() string {
								return fmt.Sprintf("%.0f ms", vm.PasteRestoreDelayMs.Get())
							}).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
						})
						ui.Slider(vm.PasteRestoreDelayMs, 50, 2000).Label("剪贴板恢复延迟").Style(s.Width(s.Fill))
					})
				})

				ui.Checkbox(vm.ShowHUD, "在屏幕底部显示无焦点状态胶囊（HUD）")
			})
		})

		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.End), s.Gap(8), s.NoShrink(true)).Children(func() {
			ui.Button("取消").OnClick(func() {
				if vm.OnCancel != nil {
					vm.OnCancel()
				}
			})
			ui.PrimaryButton("保存并生效").OnClick(func() {
				if vm.OnSave != nil {
					vm.OnSave(vm.BuildConfig(), vm.ASRAPIKey.Peek(), vm.TransAPIKey.Peek())
				}
			})
		})
	})
}
