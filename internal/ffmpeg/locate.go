package ffmpeg

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Binaries holds resolved paths to ffmpeg and ffprobe executables.
type Binaries struct {
	FFmpeg  string `json:"ffmpeg"`
	FFprobe string `json:"ffprobe"`
}

func exeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func isExecutableFile(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func resolvePairFromFFmpeg(ffmpegPath string) (Binaries, bool) {
	ffmpegPath = strings.TrimSpace(strings.Trim(ffmpegPath, `"`))
	if ffmpegPath == "" {
		return Binaries{}, false
	}
	st, err := os.Stat(ffmpegPath)
	if err == nil && st.IsDir() {
		// Directory passed: check <dir>/ffmpeg(.exe) or <dir>/bin/ffmpeg(.exe)
		cand1 := filepath.Join(ffmpegPath, exeName("ffmpeg"))
		cand2 := filepath.Join(ffmpegPath, "bin", exeName("ffmpeg"))
		if isExecutableFile(cand1) {
			ffmpegPath = cand1
		} else if isExecutableFile(cand2) {
			ffmpegPath = cand2
		} else {
			return Binaries{}, false
		}
	}
	if !isExecutableFile(ffmpegPath) {
		return Binaries{}, false
	}
	absFFmpeg, err := filepath.Abs(ffmpegPath)
	if err == nil {
		ffmpegPath = absFFmpeg
	}
	dir := filepath.Dir(ffmpegPath)
	ffprobePath := filepath.Join(dir, exeName("ffprobe"))
	if !isExecutableFile(ffprobePath) {
		if looked, err := exec.LookPath("ffprobe"); err == nil {
			ffprobePath = looked
		} else {
			ffprobePath = ""
		}
	}
	return Binaries{FFmpeg: ffmpegPath, FFprobe: ffprobePath}, true
}

// Locate searches for ffmpeg and ffprobe in custom path, env, PATH, app dir, and common install locations.
func Locate(customPath string) (Binaries, error) {
	// 1. Custom path
	if customPath != "" {
		if pair, ok := resolvePairFromFFmpeg(customPath); ok {
			return pair, nil
		}
		return Binaries{}, fmt.Errorf("未在指定路径找到 ffmpeg: %s", customPath)
	}

	// 2. Environment variable
	if envPath := os.Getenv("VIDEODISTANCE_FFMPEG"); envPath != "" {
		if pair, ok := resolvePairFromFFmpeg(envPath); ok {
			return pair, nil
		}
	}

	// 3. System PATH
	if looked, err := exec.LookPath("ffmpeg"); err == nil {
		if pair, ok := resolvePairFromFFmpeg(looked); ok {
			return pair, nil
		}
	}

	// 4. Relative to running executable and current working directory
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			exeDir,
			filepath.Join(exeDir, "ffmpeg"),
			filepath.Join(exeDir, "bin"),
		)
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates,
			cwd,
			filepath.Join(cwd, "ffmpeg"),
			filepath.Join(cwd, "bin"),
		)
	}

	// 5. Common OS installation locations
	if runtime.GOOS == "windows" {
		candidates = append(candidates,
			`C:\ffmpeg\bin`,
			`C:\ffmpeg`,
			`C:\Program Files\ffmpeg\bin`,
			`C:\Program Files (x86)\ffmpeg\bin`,
		)
		if userHome, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates,
				filepath.Join(userHome, "scoop", "shims"),
				filepath.Join(userHome, "scoop", "apps", "ffmpeg", "current", "bin"),
			)
		}
		if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
			// Check WinGet Gyan.FFmpeg links
			wingetLinks := filepath.Join(localApp, "Microsoft", "WinGet", "Links")
			candidates = append(candidates, wingetLinks)
		}
		// Also check shallow sibling ffmpeg* directories up to workspace parent (common dev setups)
		if cwd, err := os.Getwd(); err == nil {
			roots := []string{filepath.Dir(cwd), filepath.Dir(filepath.Dir(cwd)), filepath.Dir(filepath.Dir(filepath.Dir(cwd)))}
			seenRoot := map[string]bool{}
			for _, root := range roots {
				if root == "" || seenRoot[root] || len(root) <= 3 {
					continue
				}
				seenRoot[root] = true
				if entries, err := os.ReadDir(root); err == nil {
					for _, e := range entries {
						if !e.IsDir() {
							continue
						}
						sub := filepath.Join(root, e.Name())
						if strings.Contains(strings.ToLower(e.Name()), "ffmpeg") {
							candidates = append(candidates, sub, filepath.Join(sub, "bin"))
						} else if subEntries, err := os.ReadDir(sub); err == nil {
							for _, se := range subEntries {
								if se.IsDir() && strings.Contains(strings.ToLower(se.Name()), "ffmpeg") {
									p := filepath.Join(sub, se.Name())
									candidates = append(candidates, p, filepath.Join(p, "bin"))
								}
							}
						}
					}
				}
			}
		}
	} else {
		candidates = append(candidates, "/usr/local/bin", "/opt/homebrew/bin", "/usr/bin")
	}

	for _, dir := range candidates {
		if pair, ok := resolvePairFromFFmpeg(dir); ok {
			return pair, nil
		}
	}

	return Binaries{}, errors.New("未找到 ffmpeg，请将其加入系统 PATH 或在设置中手动指定 ffmpeg.exe 路径")
}
