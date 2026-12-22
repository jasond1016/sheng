package ui

import (
	"sheng/internal/app"
	"sheng/internal/domain"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	asrProviderOptions = []string{
		string(domain.ASRProviderMock),
		string(domain.ASRProviderSenseVoice),
		string(domain.ASRProviderQwen3ASR),
		string(domain.ASRProviderCohereASR),
		string(domain.ASRProviderCustomWS),
		string(domain.ASRProviderOpenAIHTTP),
	}
	asrLanguageOptions       = []string{"auto", "zh", "en", "ja", "ko"}
	asrTransportOptions      = []string{"auto", "ws", "http-vad"}
	asrTranscriptModeOptions = []string{"clean", "verbatim"}
	vadModeOptions           = []string{string(domain.VADModeEnergy), string(domain.VADModeFireRed)}

	translateProviderOptions = []string{
		string(domain.TranslateProviderDisabled),
		string(domain.TranslateProviderIndexTranslate),
		string(domain.TranslateProviderHyMT3),
		string(domain.TranslateProviderOpenAI),
		string(domain.TranslateProviderHTTP),
	}
	translateTargetOptions = []string{"zh-CN", "en", "ja", "ko"}
)

// SettingsDialog renders the 3-tab configuration modal (ASR, Translation, Audio).
func SettingsDialog(ctrl *app.Controller) {
	st := ctrl.State
	tabIdx := ui.NewSignal(0)

	ui.Watch(st.ASRProvider.Get, func(next, prev string) {
		if st.SettingsOpen.Peek() && prev != "" && next != prev && !ctrl.IsSyncingSettings() {
			ctrl.ApplyASRProviderPreset(next)
		}
	})
	ui.Watch(st.TransProvider.Get, func(next, prev string) {
		if st.SettingsOpen.Peek() && prev != "" && next != prev && !ctrl.IsSyncingSettings() {
			ctrl.ApplyTranslateProviderPreset(next)
		}
	})
	ui.Watch(st.SettingsOpen.Get, func(open, prev bool) {
		if prev && !open {
			ctrl.SyncSettingsSignals()
		}
	})

	c := ui.Current()
	size := c.Size()

	ui.Dialog(st.SettingsOpen, func(panel ui.Element) {
		panel.Style(dialogPanelStyle, s.Dynamic(func() s.Attr {
			return s.MaxHeight(max(300, size.Get().Height-48))
		}))

		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(func() {
			ui.Text("设置").Style(dialogTitleStyle)
			ui.Button("✕").Label("关闭设置").Style(iconBtnStyle).OnClick(func() {
				ctrl.SyncSettingsSignals()
				st.SettingsOpen.Set(false)
			})
		})

		ui.Segmented(tabIdx, "语音识别", "翻译", "音频与桌面").FillEqually().Label("设置分类").Style(s.NoShrink(true))

		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.Gap(10), s.PaddingTop(4)).Children(func() {
			ui.TabPanels(tabIdx,
				func() { asrSettingsTab(ctrl) },
				func() { translateSettingsTab(ctrl) },
				func() { audioSettingsTab(ctrl) },
			)
		})

		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.End), s.Gap(8), s.PaddingTop(4), s.NoShrink(true)).Children(func() {
			ui.Button("取消").OnClick(func() {
				ctrl.SyncSettingsSignals()
				st.SettingsOpen.Set(false)
			})
			ui.PrimaryButton("保存").OnClick(func() {
				ctrl.SaveSettingsFromSignals()
				st.SettingsOpen.Set(false)
			})
		})
	})
}

func asrSettingsTab(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
				ui.Text("识别引擎").Style(fieldLabelStyle)
				ui.SelectNamed(st.ASRProvider, asrProviderOptions, func(v string) string {
					return domain.ASRProvider(v).Label()
				}).Label("识别引擎").Style(s.Width(s.Fill))
			})
			ui.Column().Style(s.Width(176), s.Gap(4)).Children(func() {
				ui.Text("传输方式").Style(fieldLabelStyle)
				ui.SelectNamed(st.ASRTransport, asrTransportOptions, func(v string) string {
					switch v {
					case "ws":
						return "WebSocket 流式"
					case "http-vad":
						return "HTTP + VAD 分句"
					default:
						return "自动 (按地址)"
					}
				}).Label("传输方式").Style(s.Width(s.Fill))
			})
		})

		settingField("服务地址 (WebSocket / HTTP)", func() {
			ui.TextInput(st.ASREndpoint).
				Placeholder("http://127.0.0.1:50000/api/v1/asr 或 ws://127.0.0.1:8765/ws/asr").
				Label("ASR 服务地址").
				Style(s.Width(s.Fill))
		})

		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
				ui.Text("模型名称").Style(fieldLabelStyle)
				ui.TextInput(st.ASRModel).Placeholder("CohereLabs/cohere-transcribe-2.0 / iic/SenseVoiceSmall / Qwen/Qwen3-ASR-1.7B").Label("模型名称").Style(s.Width(s.Fill))
			})
			ui.Column().Style(s.Width(160), s.Gap(4)).Children(func() {
				ui.Text("识别语言").Style(fieldLabelStyle)
				ui.SelectNamed(st.ASRLanguage, asrLanguageOptions, func(v string) string {
					switch v {
					case "auto":
						return "自动检测"
					case "zh":
						return "中文 (zh)"
					case "en":
						return "English (en)"
					case "ja":
						return "日本語 (ja)"
					case "ko":
						return "한국어 (ko)"
					default:
						return v
					}
				}).Label("识别语言").Style(s.Width(s.Fill))
			})
		})

		ui.Show(func() bool { return st.ASRProvider.Get() == string(domain.ASRProviderCohereASR) }, func() {
			settingField("转录模式", func() {
				ui.SelectNamed(st.ASRTranscriptMode, asrTranscriptModeOptions, func(v string) string {
					if v == "verbatim" {
						return "逐字模式 (verbatim · 保留原始口语停顿)"
					}
					return "顺滑模式 (clean · 自动去除口癖与重复，推荐)"
				}).Label("转录模式").Style(s.Width(s.Fill))
			})
		})

		settingField("API Key（本地或局域网服务可留空）", func() {
			ui.TextInput(st.ASRAPIKey).
				Password(true).
				Placeholder("Bearer Token / API Key（通过系统凭据管理器加密保存）").
				Label("ASR API Key").
				Style(s.Width(s.Fill))
		})

		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.PaddingTop(2)).Children(func() {
			ui.Button("测试连接").
				Disabled(st.ASRTesting).
				OnClick(ctrl.TestASRConnection)
			ui.Text(st.ASRTestResult).Style(
				s.FontSize(12),
				s.Grow(1),
				s.MaxLines(4),
				s.Dynamic(func() s.Attr {
					if st.ASRTesting.Get() {
						return s.TextColor(s.Palette.TextMuted)
					}
					if st.ASRTestOK.Get() {
						return s.TextColor(s.Palette.Success)
					}
					return s.TextColor(s.Palette.Danger)
				}),
			)
		})

		ui.Text("SenseVoice Small 支持 /api/v1/asr、/v1/audio/transcriptions 或 ws://；Qwen3-ASR 与 Cohere Transcribe 2 (2B / Nano 450M，支持 clean/verbatim) 走 /v1/audio/transcriptions。").
			Style(mutedTextStyle)
	})
}

func translateSettingsTab(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		settingField("翻译服务", func() {
			ui.SelectNamed(st.TransProvider, translateProviderOptions, func(v string) string {
				switch domain.TranslateProvider(v) {
				case domain.TranslateProviderIndexTranslate:
					return "Index-Translate 本地专职翻译 (Q8_0/Q4 · 中/英/日)"
				case domain.TranslateProviderHyMT3:
					return "Hy-MT3 混元本地翻译 (Q8_0 · 102 语种 · 推荐)"
				case domain.TranslateProviderOpenAI:
					return "OpenAI 兼容接口 (Ollama / LM Studio / 云端)"
				case domain.TranslateProviderHTTP:
					return "自定义 HTTP JSON 接口"
				default:
					return "已关闭"
				}
			}).Label("翻译服务").Style(s.Width(s.Fill))
		})
		settingField("接口地址", func() {
			ui.TextInput(st.TransEndpoint).
				Placeholder("http://127.0.0.1:8080/v1/chat/completions 或 http://127.0.0.1:11434/v1/chat/completions").
				Label("翻译接口地址").
				Style(s.Width(s.Fill))
		})
		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Gap(10)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
				ui.Text("模型名称").Style(fieldLabelStyle)
				ui.TextInput(st.TransModel).Placeholder("Hy-MT3-1.8B / Index-Translate-2B / qwen2.5:7b").Label("翻译模型").Style(s.Width(s.Fill))
			})
			ui.Column().Style(s.Width(160), s.Gap(4)).Children(func() {
				ui.Text("目标语言").Style(fieldLabelStyle)
				ui.SelectNamed(st.TransTargetLang, translateTargetOptions, func(v string) string {
					switch v {
					case "zh-CN":
						return "简体中文"
					case "en":
						return "English"
					case "ja":
						return "日本語"
					case "ko":
						return "한국어"
					default:
						return v
					}
				}).Label("目标语言").Style(s.Width(s.Fill))
			})
		})

		settingField("API Key（本地 llama-server / Ollama / DeepLX 可留空）", func() {
			ui.TextInput(st.TransAPIKey).
				Password(true).
				Placeholder("Bearer Token / API Key（通过系统凭据管理器加密保存）").
				Label("翻译 API Key").
				Style(s.Width(s.Fill))
		})

		ui.Checkbox(st.TransLivePreview, "启用实时流式防抖预览翻译（长句边说边预译）")

		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.PaddingTop(2)).Children(func() {
			ui.Button("测试翻译连接").
				Disabled(st.TransTesting).
				OnClick(ctrl.TestTranslateConnection)
			ui.Text(st.TransTestResult).Style(
				s.FontSize(12),
				s.Grow(1),
				s.MaxLines(4),
				s.Dynamic(func() s.Attr {
					if st.TransTesting.Get() {
						return s.TextColor(s.Palette.TextMuted)
					}
					if st.TransTestOK.Get() {
						return s.TextColor(s.Palette.Success)
					}
					return s.TextColor(s.Palette.Danger)
				}),
			)
		})

		ui.Text("支持 Hy-MT3-1.8B (Q8_0，102 语种，官方无 system 提示词)、Index-Translate-2B / 9B (Q8_0 / Q4_K_M，自动禁思考)、Ollama / LM Studio / 云端 OpenAI，以及 DeepLX / LibreTranslate 等 HTTP JSON 服务。").
			Style(mutedTextStyle)
	})
}

func audioSettingsTab(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		ui.Checkbox(st.AudioHighPass, "麦克风启用 80 Hz 高通滤波（减弱底噪与喷麦）")

		settingField("VAD 语音活动检测模式", func() {
			ui.SelectNamed(st.AudioVADMode, vadModeOptions, func(v string) string {
				if v == string(domain.VADModeFireRed) {
					return "FireRedVAD 神经人声检测 (推荐 · 抗 BGM/杂音)"
				}
				return "内置能量阈值 (dBFS · 零依赖)"
			}).Label("VAD 语音活动检测模式").Style(s.Width(s.Fill))
		})

		ui.Show(func() bool { return st.AudioVADMode.Get() != string(domain.VADModeFireRed) }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
					ui.Text("VAD 语音活动检测阈值").Style(fieldLabelStyle)
					ui.Textf("%.0f dBFS", st.AudioVADThresh).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
				})
				ui.Slider(st.AudioVADThresh, -65, -20).Label("VAD 语音检测阈值").Style(s.Width(s.Fill))
				ui.Text("数值越低对轻声越敏感；安静会议室建议 -45 ~ -38 dBFS。").Style(mutedTextStyle)
			})
		})

		ui.Show(func() bool { return st.AudioVADMode.Get() == string(domain.VADModeFireRed) }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
						ui.Text("FireRedVAD 人声置信度阈值").Style(fieldLabelStyle)
						ui.Textf("%.2f", st.AudioFireRedThresh).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
					})
					ui.Slider(st.AudioFireRedThresh, 0.15, 0.85).Label("FireRedVAD 人声置信度阈值").Style(s.Width(s.Fill))
					ui.Text("越高越严格过滤背景音乐与键盘声（推荐 0.35～0.45）；连接失败时会自动回退内置能量检测。").Style(mutedTextStyle)
				})

				settingField("FireRedVAD 服务地址（留空自动复用当前 ASR 的 /ws/vad）", func() {
					ui.TextInput(st.AudioVADEndpoint).
						Placeholder("留空自动跟随 ASR，或填写 ws://127.0.0.1:50001/ws/vad").
						Label("FireRedVAD 服务地址").
						Style(s.Width(s.Fill))
				})

				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
					ui.Button("测试 VAD 连接").
						Disabled(st.VADTesting).
						OnClick(ctrl.TestVADConnection)
					ui.Text(st.VADTestResult).Style(
						s.FontSize(12),
						s.Grow(1),
						s.MaxLines(4),
						s.Dynamic(func() s.Attr {
							if st.VADTesting.Get() {
								return s.TextColor(s.Palette.TextMuted)
							}
							if st.VADTestOK.Get() {
								return s.TextColor(s.Palette.Success)
							}
							return s.TextColor(s.Palette.Danger)
						}),
					)
				})
			})
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center)).Children(func() {
				ui.Text("最长强制切句时长").Style(fieldLabelStyle)
				ui.Textf("%.0f 秒", st.AudioMaxUtterSec).Style(s.FontSize(12), s.TextColor(s.Palette.Text))
			})
			ui.Slider(st.AudioMaxUtterSec, 3, 15).Label("最长强制切句时长").Style(s.Width(s.Fill))
			ui.Text("连续发言不间断时，超过此时长自动切分上屏；调小可加快出字速度（推荐 5～7 秒）。").Style(mutedTextStyle)
		})

		ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(10)).Children(func() {
			ui.Button("刷新音频设备").OnClick(func() {
				go ctrl.RefreshDevices()
				ctrl.Toast("正在刷新音频设备列表...")
			})
		})

		ui.Divider()

		settingField("全局启停快捷键（后台任意窗口可一键开始/停止转录）", func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.ShortcutRecorder(st.GlobalHotkey).
						Label("全局启停快捷键").
						Placeholder("点击录制快捷键（Backspace 清除）").
						OnRecording(func(on bool) {
							ctrl.SetHotkeySuspended(on)
						}).
						Style(s.Grow(1))
					ui.Button("恢复默认").
						Tooltip("重置为 Ctrl+Shift+Space").
						OnClick(func() {
							st.GlobalHotkey.Set(app.ParseHotkeyOrZero(domain.DefaultConfig().GlobalHotkey))
						})
				})
				ui.Text(st.HotkeyStatus).Style(
					s.FontSize(12),
					s.Dynamic(func() s.Attr {
						if st.HotkeyOK.Get() {
							return s.TextColor(s.Palette.Success)
						}
						return s.TextColor(s.Palette.Danger)
					}),
				)
				ui.Text("支持组合键（如 Ctrl+Shift+Space、Alt+Shift+R）或功能键 F1-F12；点击右侧清除按钮可禁用。").
					Style(mutedTextStyle)
			})
		})

		ui.Checkbox(st.CloseToTray, "点击关闭按钮时最小化到系统托盘（通过托盘右键菜单退出）")
	})
}

func settingField(label string, content func()) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Text(label).Style(fieldLabelStyle)
		content()
	})
}
