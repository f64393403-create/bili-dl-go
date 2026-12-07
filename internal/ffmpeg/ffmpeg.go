// Package ffmpeg implements ffmpeg discovery and zero-loss audio (re)mux operations.
//
// Two operations, both with "-c:a copy -movflags +faststart" (no re-encode, no quality loss):
//   - RepairAudioContainer: remux an M4A into a standard ISOM container with
//     "+faststart" (moov box moved to the front) for "-a" direct audio downloads.
//   - ExtractAudio: pull the first audio stream out of a downloaded MP4 directly
//     into a "+faststart" ISOM M4A in a single ffmpeg pass for "all" mode.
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

// ExtractAudio copies the first audio stream from videoPath directly into a
// faststart ISOM container at audioDir/<stem>.m4a in a single ffmpeg pass.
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
	tempPath := filepath.Join(audioDir, fmt.Sprintf("_temp_%s_%s.m4a", stem, randomHex8()))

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
		"-movflags", "+faststart",
		tempPath,
	})

	if rc != 0 {
		_ = os.Remove(tempPath)
		return ExtractResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 音频提取失败%s", stderrDetail(stderr))},
			},
		}
	}

	info, err := StatFn(tempPath)
	if err != nil || info.Size() == 0 {
		_ = os.Remove(tempPath)
		return ExtractResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 音频提取失败%s", stderrDetail(stderr))},
			},
		}
	}

	if err := RenameFn(tempPath, audioPath); err != nil {
		_ = os.Remove(tempPath)
		return ExtractResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 音频提取失败（无法写入目标文件: %v）", err)},
			},
		}
	}

	return ExtractResult{
		Success: true,
		Messages: []config.Message{
			{Level: "info", Text: fmt.Sprintf("[提取音频] %s", stem)},
			{Level: "ok", Text: fmt.Sprintf("[完成!] 容器已修复: %s", audioPath)},
		},
		AudioPath: audioPath,
	}
}

// MuxResult holds the outcome of a lossless video + audio MP4 container merge.
type MuxResult struct {
	Success    bool
	Messages   []config.Message
	OutputPath string
}

// MuxVideoAudio merges a raw DASH video stream and audio stream into an MP4
// container with "-c copy" via an atomic temporary file.
func MuxVideoAudio(videoStreamPath, audioStreamPath, outputMP4Path, ffmpegBin string) MuxResult {
	if err := MkdirAllFn(filepath.Dir(outputMP4Path), 0o755); err != nil {
		return MuxResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 无法创建视频目录: %v", err)},
			},
		}
	}

	stem := fileStem(outputMP4Path)
	tempPath := filepath.Join(filepath.Dir(outputMP4Path), fmt.Sprintf("_temp_%s_%s.mp4", stem, randomHex8()))

	rc, stderr := RunFn([]string{
		ffmpegBin,
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-i", videoStreamPath,
		"-i", audioStreamPath,
		"-map", "0:v:0",
		"-map", "1:a:0",
		"-c", "copy",
		tempPath,
	})
	if rc != 0 {
		_ = os.Remove(tempPath)
		return MuxResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 音视频合并失败%s", stderrDetail(stderr))},
			},
		}
	}

	info, err := StatFn(tempPath)
	if err != nil || info.Size() == 0 {
		_ = os.Remove(tempPath)
		return MuxResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 音视频合并失败%s", stderrDetail(stderr))},
			},
		}
	}

	if err := RenameFn(tempPath, outputMP4Path); err != nil {
		_ = os.Remove(tempPath)
		return MuxResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 无法写入合并视频文件: %v", err)},
			},
		}
	}

	return MuxResult{
		Success:    true,
		OutputPath: outputMP4Path,
	}
}

// RemuxAudioToM4A remuxes a raw DASH audio stream directly into destM4APath
// with "-c:a copy -movflags +faststart" in a single atomic pass.
func RemuxAudioToM4A(srcAudioStreamPath, destM4APath, ffmpegBin string) RepairResult {
	if err := MkdirAllFn(filepath.Dir(destM4APath), 0o755); err != nil {
		return RepairResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 无法创建音频目录: %v", err)},
			},
		}
	}

	stem := fileStem(destM4APath)
	tempPath := filepath.Join(filepath.Dir(destM4APath), fmt.Sprintf("_temp_%s_%s.m4a", stem, randomHex8()))

	rc, stderr := RunFn([]string{
		ffmpegBin,
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-i", srcAudioStreamPath,
		"-map", "0:a:0",
		"-vn",
		"-c:a", "copy",
		"-map_metadata", "0",
		"-movflags", "+faststart",
		tempPath,
	})
	if rc != 0 {
		_ = os.Remove(tempPath)
		return RepairResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 容器修复失败%s", stderrDetail(stderr))},
			},
		}
	}

	info, err := StatFn(tempPath)
	if err != nil || info.Size() == 0 {
		_ = os.Remove(tempPath)
		return RepairResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 容器修复失败%s", stderrDetail(stderr))},
			},
		}
	}

	if err := RenameFn(tempPath, destM4APath); err != nil {
		_ = os.Remove(tempPath)
		return RepairResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 容器修复失败（无法写入文件: %v）", err)},
			},
		}
	}

	return RepairResult{
		Success: true,
		Messages: []config.Message{
			{Level: "ok", Text: fmt.Sprintf("[完成!] 容器已修复: %s", destM4APath)},
		},
	}
}
