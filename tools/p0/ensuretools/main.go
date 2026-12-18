// Command ensuretools probes the local Go toolchain without installing,
// writing or modifying anything. Exit code 0 = go and goimports both
// present, 1 = at least one missing.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

func main() {
	goPath := findGo()
	importsPath := findGoimports()

	if goPath == "" {
		fmt.Println("go          MISSING")
	} else {
		fmt.Printf("go          %s  %s\n", goPath, run(10*time.Second, goPath, "version"))
		fmt.Printf("  go env: GOPROXY=%s GOTOOLCHAIN=%s\n",
			run(10*time.Second, goPath, "env", "GOPROXY"),
			run(10*time.Second, goPath, "env", "GOTOOLCHAIN"))
	}
	if importsPath == "" {
		fmt.Println("goimports   MISSING")
	} else {
		ver := run(10*time.Second, importsPath, "version")
		if ver == "" && goPath != "" {
			ver = run(10*time.Second, goPath, "version", importsPath)
		}
		fmt.Printf("goimports   %s  %s\n", importsPath, ver)
	}

	fmt.Println("proxy note: the install-time session used https://goproxy.cn,direct after",
		"proxy.golang.org timed out; nothing was persisted, and this script only reports",
		"the live go env values above")
	if goPath == "" || importsPath == "" {
		fmt.Println("missing tool(s) — install them before build gates (GOTOOLCHAIN=local avoids toolchain downloads)")
		os.Exit(1)
	}
	fmt.Println("all required tools present")
}

func findGo() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	var candidates []string
	if goroot := os.Getenv("GOROOT"); goroot != "" {
		candidates = append(candidates, filepath.Join(goroot, "bin", exeName("go")))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, globNewest(filepath.Join(home, "sdk", "go*", "bin", exeName("go"))))
		candidates = append(candidates, filepath.Join(home, "go", "bin", exeName("go")))
	}
	switch runtime.GOOS {
	case "windows":
		candidates = append(candidates,
			`C:\Go\bin\go.exe`,
			`C:\Program Files\Go\bin\go.exe`,
		)
		for _, drive := range []string{`C:\`, `D:\`, `E:\`} {
			candidates = append(candidates, globNewest(filepath.Join(drive, "Projects", "tools", "go*", "bin", "go.exe")))
		}
	default:
		candidates = append(candidates,
			"/usr/local/go/bin/go",
			"/usr/lib/go/bin/go",
		)
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	return ""
}

func findGoimports() string {
	if p, err := exec.LookPath("goimports"); err == nil {
		return p
	}
	var candidates []string
	if gobin := os.Getenv("GOBIN"); gobin != "" {
		candidates = append(candidates, filepath.Join(gobin, exeName("goimports")))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, "go", "bin", exeName("goimports")))
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	return ""
}

func run(timeout time.Duration, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func exeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

// globNewest returns the match with the largest embedded numeric version
// (go1.27.5 wins over go1.22) so a machine with several SDKs reports the
// one the repo really needs. Non-version matches are kept in glob order.
func globNewest(pattern string) string {
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}
	sort.SliceStable(matches, func(i, j int) bool {
		vi, oki := versionNums(matches[i])
		vj, okj := versionNums(matches[j])
		if !oki || !okj {
			return oki
		}
		return cmpVersions(vi, vj) > 0
	})
	return matches[0]
}

func versionNums(path string) ([]int, bool) {
	// The version lives in the SDK directory (…/go1.27.5/…), not in the
	// binary's file name, so scan the full path for a go<digits> segment.
	m := versionPattern.FindStringSubmatch(path)
	if m == nil {
		return nil, false
	}
	var nums []int
	for _, part := range strings.Split(m[1], ".") {
		n, digits := 0, 0
		for _, c := range part {
			if c < '0' || c > '9' {
				digits = 0
				break
			}
			n = n*10 + int(c-'0')
			digits++
		}
		if digits == 0 {
			return nil, false
		}
		nums = append(nums, n)
	}
	return nums, len(nums) > 0
}

var versionPattern = regexp.MustCompile(`go(\d+(?:\.\d+)*)`)

func cmpVersions(a, b []int) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		var av, bv int
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			if av > bv {
				return 1
			}
			return -1
		}
	}
	return 0
}
