// Package ffmpeg implements ffmpeg discovery and zero-loss audio (re)mux operations.
//
// Two operations, both with "-c:a copy" (no re-encode, no quality loss):
//   - RepairAudioContainer: remux an M4A into a standard ISOM container with
//     "+faststart" (moov box moved to the front). Both the "a" mode and "all"
//     mode's extracted audio pass through this for foobar2000 compatibility.
//   - ExtractAudio: pull the first audio stream out of a downloaded MP4 into
//     an M4A, then standardize the container via RepairAudioContainer.
//
// Pure logic — returns RepairResult / ExtractResult values and never calls ui
// functions directly.
package ffmpeg

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
)

// Injectable process and filesystem hooks for unit testing all failure branches.
var (
	LookPathFn = exec.LookPath
	RunFn      = defaultRun
	StatFn     = os.Stat
	RenameFn   = os.Rename
	MkdirAllFn = os.MkdirAll
)

// RepairResult holds the outcome of an audio container repair.
type RepairResult struct {
	Success  bool
	Messages []config.Message
}

// ExtractResult holds the outcome of an audio extraction + container repair.
type ExtractResult struct {
	Success   bool
	Messages  []config.Message
	AudioPath string
}

// FindFFmpeg locates ffmpeg on PATH, returning "" if not found.
func FindFFmpeg() string {
	p, err := LookPathFn("ffmpeg")
	if err != nil {
		return ""
	}
	return p
}

func defaultRun(args []string) (int, string) {
	cmd := exec.Command(args[0], args[1:]...)
	hideConsoleWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	rc := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			rc = exitErr.ExitCode()
		} else {
			rc = 1
		}
	}
	return rc, strings.TrimSpace(stderr.String())
}

func stderrDetail(stderr string) string {
	if stderr == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(stderr, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			return ": " + trimmed
		}
	}
	return ""
}

func randomHex8() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}

func fileStem(path string) string {
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext)
}

// RepairAudioContainer performs a zero-copy remux to a faststart ISOM container.
// On failure, any temporary file is cleaned up and the original file is preserved.
func RepairAudioContainer(audioPath, ffmpegBin string) RepairResult {
	if _, err := os.Stat(audioPath); err != nil {
		return RepairResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 待修复的音频文件不存在: %s", audioPath)},
			},
		}
	}

	tempName := fmt.Sprintf("_temp_%s_%s.m4a", fileStem(audioPath), randomHex8())
	tempPath := filepath.Join(filepath.Dir(audioPath), tempName)

	rc, stderr := RunFn([]string{
		ffmpegBin,
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-i", audioPath,
		"-map", "0:a",
		"-c:a", "copy",
		"-map_metadata", "0",
		"-movflags", "+faststart",
		tempPath,
	})

	if rc == 0 {
		if _, err := os.Stat(tempPath); err == nil {
			origInfo, errOrig := StatFn(audioPath)
			newInfo, errNew := StatFn(tempPath)
			if errOrig != nil || errNew != nil {
				statErr := errOrig
				if statErr == nil {
					statErr = errNew
				}
				_ = os.Remove(tempPath)
				return RepairResult{
					Success: false,
					Messages: []config.Message{
						{Level: "error", Text: fmt.Sprintf("[失败] 无法读取文件大小: %v", statErr)},
					},
				}
			}
			if float64(newInfo.Size()) > float64(origInfo.Size())*config.RepairMinSizeRatio {
				if err := RenameFn(tempPath, audioPath); err != nil {
					_ = os.Remove(tempPath)
					return RepairResult{
						Success: false,
						Messages: []config.Message{
							{Level: "error", Text: fmt.Sprintf("[失败] 容器修复失败（无法替换文件: %v），保留原文件", err)},
						},
					}
				}
				return RepairResult{
					Success: true,
					Messages: []config.Message{
						{Level: "ok", Text: fmt.Sprintf("[完成!] 容器已修复: %s", audioPath)},
					},
				}
			}
		}
	}

	_ = os.Remove(tempPath)
	return RepairResult{
		Success: false,
		Messages: []config.Message{
			{Level: "error", Text: fmt.Sprintf("[失败] 容器修复失败%s，保留原文件", stderrDetail(stderr))},
		},
	}
}

// ExtractAudio copies the first audio stream from videoPath into audioDir/<stem>.m4a,
// then standardizes the container via RepairAudioContainer.
func ExtractAudio(videoPath, audioDir, ffmpegBin string) ExtractResult {
	if err := MkdirAllFn(audioDir, 0o755); err != nil {
		return ExtractResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 无法创建音频目录 %s: %v", audioDir, err)},
			},
		}
	}

	stem := fileStem(videoPath)
	audioPath := filepath.Join(audioDir, stem+".m4a")

	rc, stderr := RunFn([]string{
		ffmpegBin,
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-i", videoPath,
		"-map", "0:a:0?",
		"-vn",
		"-c:a", "copy",
		"-map_metadata", "0",
		audioPath,
	})

	if rc != 0 {
		return ExtractResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 音频提取失败%s", stderrDetail(stderr))},
			},
		}
	}
	if _, err := os.Stat(audioPath); err != nil {
		return ExtractResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 音频提取失败%s", stderrDetail(stderr))},
			},
		}
	}

	repair := RepairAudioContainer(audioPath, ffmpegBin)
	msgs := append([]config.Message{{Level: "info", Text: fmt.Sprintf("[提取音频] %s", stem)}}, repair.Messages...)
	if !repair.Success {
		return ExtractResult{
			Success:  false,
			Messages: msgs,
		}
	}
	return ExtractResult{
		Success:   true,
		Messages:  msgs,
		AudioPath: audioPath,
	}
}
