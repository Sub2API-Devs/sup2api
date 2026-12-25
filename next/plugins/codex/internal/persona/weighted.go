package persona

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

const weightedDesktopCalVer = codexprim.DefaultDesktopCalVer

type weightedBucket struct {
	weight        float64
	originator    string
	suffixVersion string
	desktop       bool
	osEntries     []string
	shells        []string
}

// weightedOnboardingBuckets favors macOS (60%), then Windows (30%), then Linux (10%).
var weightedOnboardingBuckets = []weightedBucket{
	{
		weight:        0.35,
		originator:    "Codex Desktop",
		suffixVersion: weightedDesktopCalVer,
		desktop:       true,
		osEntries: []string{
			"Mac OS 15.7.1; arm64", "Mac OS 15.6.1; arm64", "Mac OS 15.5.0; arm64",
			"Mac OS 26.2.0; arm64", "Mac OS 26.1.0; arm64", "Mac OS 14.8.1; arm64",
			"Mac OS 15.7.1; x86_64", "Mac OS 15.5.0; x86_64",
		},
		shells: []string{"unknown"},
	},
	{
		weight:        0.25,
		originator:    DefaultOriginator,
		suffixVersion: OfficialVersion,
		osEntries: []string{
			"Mac OS 15.7.1; arm64", "Mac OS 15.6.1; arm64", "Mac OS 15.5.0; arm64",
			"Mac OS 26.2.0; arm64", "Mac OS 26.1.0; arm64", "Mac OS 14.8.1; arm64",
			"Mac OS 15.7.1; x86_64",
		},
		shells: []string{
			"Apple_Terminal/455", "iTerm.app/3.5.11", "ghostty/1.1.3", "vscode/1.105.1",
			"WarpTerminal", "WezTerm/20240203-110809-5046fc22", "kitty", "Alacritty",
			"tmux-256color", "zellij", "Rex", "Orca",
		},
	},
	{
		weight:        0.15,
		originator:    "Codex Desktop",
		suffixVersion: weightedDesktopCalVer,
		desktop:       true,
		osEntries: []string{
			"Windows 10.0.26100; x86_64", "Windows 10.0.26200; x86_64",
			"Windows 10.0.22631; x86_64", "Windows 10.0.22621; x86_64",
			"Windows 10.0.19045; x86_64", "Windows 10.0.26100; arm64",
			"Windows 10.0.26200; arm64",
		},
		shells: []string{"unknown"},
	},
	{
		weight:        0.15,
		originator:    DefaultOriginator,
		suffixVersion: OfficialVersion,
		osEntries: []string{
			"Windows 10.0.26100; x86_64", "Windows 10.0.26200; x86_64",
			"Windows 10.0.22631; x86_64", "Windows 10.0.19045; x86_64",
			"Windows 10.0.26100; arm64", "Windows 10.0.26200; arm64",
		},
		shells: []string{
			"WindowsTerminal", "pwsh", "powershell", "cmd", "vscode/1.105.1",
			"WezTerm/20240203-110809-5046fc22", "Alacritty", "WarpTerminal",
			"mintty/3.7.7", "xterm-256color",
		},
	},
	{
		weight:        0.10,
		originator:    DefaultOriginator,
		suffixVersion: OfficialVersion,
		osEntries: []string{
			"Ubuntu 24.4.0; x86_64", "Ubuntu 24.10.0; x86_64", "Ubuntu 22.4.0; x86_64",
			"Ubuntu 24.4.0; aarch64", "Debian 13.0.0; x86_64", "Debian 12.0.0; x86_64",
			"Arch Linux Unknown; x86_64", "Fedora 41.0.0; x86_64", "Rocky Linux 9.5.0; x86_64",
			"Alpine 3.21.0; x86_64", "NixOS 24.11.0; x86_64",
		},
		shells: []string{
			"xterm-256color", "bash", "zsh", "fish", "tmux-256color", "zellij",
			"vscode/1.105.1", "gnome-terminal", "Konsole/241203", "ghostty/1.1.3",
			"kitty", "Alacritty", "WezTerm/20240203-110809-5046fc22", "WarpTerminal",
			"Rex", "Orca",
		},
	},
}

func unitClamp(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v >= 1 {
		return 0.999999999
	}
	return v
}

// PickWeightedAgent deterministically selects a weighted (Agent, tlsProfile) pair
// given uniform samples rBucket, rOS, rShell in [0, 1).
func PickWeightedAgent(rBucket, rOS, rShell float64) (Agent, string) {
	target := unitClamp(rBucket)
	b := weightedOnboardingBuckets[len(weightedOnboardingBuckets)-1]
	acc := 0.0
	for _, cand := range weightedOnboardingBuckets {
		acc += cand.weight
		if target < acc {
			b = cand
			break
		}
	}
	osEntry := b.osEntries[int(unitClamp(rOS)*float64(len(b.osEntries)))]
	shell := b.shells[int(unitClamp(rShell)*float64(len(b.shells)))]
	ua := fmt.Sprintf("%s/%s (%s) %s (%s; %s)", b.originator, OfficialVersion, osEntry, shell, b.originator, b.suffixVersion)
	return Agent{UserAgent: ua, Originator: b.originator}, codexprim.TLSProfileForUserAgent(ua)
}

func cryptoRandUnit() float64 {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0.1
	}
	// Scale top 53 bits to [0, 1).
	return float64(binary.BigEndian.Uint64(buf[:])>>11) / float64(uint64(1)<<53)
}

// PickRandomWeightedAgent selects a fresh weighted (Agent, tlsProfile) pair
// using crypto/rand (60% macOS, 30% Windows, 10% Linux).
func PickRandomWeightedAgent() (Agent, string) {
	return PickWeightedAgent(cryptoRandUnit(), cryptoRandUnit(), cryptoRandUnit())
}
