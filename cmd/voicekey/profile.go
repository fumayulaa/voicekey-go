package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/dsp"
	"github.com/fumayulaa/voicekey-go/internal/settings"
	"github.com/fumayulaa/voicekey-go/pkg/vkplugin"
	"github.com/fumayulaa/voicekey-go/pkg/vkprofile"
)

func runProfileCLI(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: voicekey profile <list|show|init|validate|test> [flags]")
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]
	dataDir := settings.DataDir()
	defaultPath := filepath.Join(dataDir, "profiles.json")

	switch sub {
	case "list":
		fs := flag.NewFlagSet("profile list", flag.ContinueOnError)
		file := fs.String("file", "", "Optional profiles.json path")
		asJSON := fs.Bool("json", false, "Output JSON")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		eng, err := loadProfileEngine(dataDir, *file)
		if err != nil {
			return err
		}
		defer eng.Close()
		list := eng.ListProfiles()
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(list)
		}
		for _, p := range list {
			mark := " "
			if p.Active {
				mark = "*"
			}
			fmt.Printf("%s %-22s %s (%s)\n", mark, p.ID, p.Name, strings.Join(p.Tags, ","))
		}
		return nil

	case "show":
		fs := flag.NewFlagSet("profile show", flag.ContinueOnError)
		file := fs.String("file", "", "Optional profiles.json path")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		eng, err := loadProfileEngine(dataDir, *file)
		if err != nil {
			return err
		}
		defer eng.Close()
		b, err := eng.BundleJSON()
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil

	case "init":
		fs := flag.NewFlagSet("profile init", flag.ContinueOnError)
		file := fs.String("file", defaultPath, "Output profiles.json path")
		force := fs.Bool("force", false, "Overwrite existing file")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if !*force {
			if _, err := os.Stat(*file); err == nil {
				return fmt.Errorf("%s already exists (use --force to overwrite)", *file)
			}
		}
		if err := vkprofile.SaveBundleFile(*file, vkprofile.DefaultBundle()); err != nil {
			return err
		}
		fmt.Printf("wrote default multi-profile bundle to %s\n", *file)
		return nil

	case "validate":
		fs := flag.NewFlagSet("profile validate", flag.ContinueOnError)
		file := fs.String("file", defaultPath, "Path to profiles.json")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		eng, err := loadProfileEngine(dataDir, *file)
		if err != nil {
			return err
		}
		defer eng.Close()
		fmt.Printf("OK: %d profiles validated (active=%s, providers=%d)\n",
			len(eng.ListProfiles()), eng.ActiveProfileID(), len(eng.RegisteredProviderIDs()))
		return nil

	case "test":
		fs := flag.NewFlagSet("profile test", flag.ContinueOnError)
		file := fs.String("file", "", "Optional profiles.json path")
		profileID := fs.String("profile", "", "Profile ID (default: activeProfile)")
		wavPath := fs.String("wav", "", "16 kHz mono 16-bit PCM WAV file")
		timeoutSec := fs.Int("timeout", 25, "Timeout in seconds")
		asJSON := fs.Bool("json", false, "Output JSON")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if strings.TrimSpace(*wavPath) == "" {
			return fmt.Errorf("missing --wav <16k-mono-pcm16.wav>")
		}
		pcm, err := readPCM16WAV(*wavPath)
		if err != nil {
			return err
		}
		eng, err := loadProfileEngine(dataDir, *file)
		if err != nil {
			return err
		}
		defer eng.Close()

		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
		defer cancel()

		var mu sync.Mutex
		var partials []string
		var finalEv *vkplugin.TranscriptEvent
		var errEv *vkplugin.TranscriptEvent
		var candidates []vkplugin.CandidateResult
		doneCh := make(chan struct{})
		var doneOnce sync.Once
		finish := func() { doneOnce.Do(func() { close(doneCh) }) }

		ctx = vkplugin.WithCandidateObserver(ctx, func(_ string, final bool, cands []vkplugin.CandidateResult) {
			if final {
				mu.Lock()
				candidates = append([]vkplugin.CandidateResult(nil), cands...)
				mu.Unlock()
			}
		})

		t0 := time.Now()
		var firstPartialMS int64
		sess, err := eng.StartSession(ctx, *profileID, fmt.Sprintf("cli-prof-%d", t0.UnixMilli()), func(ev vkplugin.TranscriptEvent) {
			mu.Lock()
			defer mu.Unlock()
			switch ev.Type {
			case vkplugin.EventPartial:
				if firstPartialMS == 0 && strings.TrimSpace(ev.Text) != "" {
					firstPartialMS = time.Since(t0).Milliseconds()
				}
				partials = append(partials, ev.Text)
			case vkplugin.EventFinal:
				cp := ev
				finalEv = &cp
				finish()
			case vkplugin.EventError, vkplugin.EventAuthExpired:
				cp := ev
				errEv = &cp
				finish()
			}
		})
		if err != nil {
			return err
		}

		// Stream at 20 ms chunks (320 samples) with realistic pacing.
		for off := 0; off < len(pcm); off += dsp.FrameSamples {
			end := off + dsp.FrameSamples
			if end > len(pcm) {
				end = len(pcm)
			}
			chunk := make([]int16, dsp.FrameSamples)
			copy(chunk, pcm[off:end])
			if err := sess.PushFrame(ctx, vkplugin.EncodedFrame{PCM16: chunk}); err != nil {
				_ = sess.Cancel()
				return err
			}
			time.Sleep(15 * time.Millisecond)
		}
		if err := sess.Finish(ctx); err != nil {
			return err
		}

		select {
		case <-doneCh:
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for profile result")
		}

		elapsedMS := time.Since(t0).Milliseconds()
		mu.Lock()
		defer mu.Unlock()
		res := map[string]any{
			"profile":          *profileID,
			"active_profile":   eng.ActiveProfileID(),
			"elapsed_ms":       elapsedMS,
			"first_partial_ms": firstPartialMS,
			"partials_count":   len(partials),
			"candidates":       candidates,
		}
		if finalEv != nil {
			res["provider"] = finalEv.ProviderID
			res["text"] = finalEv.Text
		}
		if errEv != nil {
			res["error"] = errEv.Message
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}
		if errEv != nil {
			return fmt.Errorf("profile error: %s", errEv.Message)
		}
		fmt.Printf("profile=%s provider=%s elapsed=%dms first_partial=%dms text=%q\n",
			eng.ActiveProfileID(), finalEv.ProviderID, elapsedMS, firstPartialMS, finalEv.Text)
		for _, c := range candidates {
			sel := " "
			if c.Selected {
				sel = "*"
			}
			fmt.Printf("  %s [%s] %dms err=%q text=%q\n", sel, c.ProviderID, c.LatencyMS, c.Err, c.Text)
		}
		return nil

	default:
		return fmt.Errorf("unknown profile subcommand %q (expected list|show|init|validate|test)", sub)
	}
}

func loadProfileEngine(dataDir, file string) (*vkprofile.Engine, error) {
	opts := vkprofile.EngineOptions{DataDir: dataDir}
	if strings.TrimSpace(file) != "" {
		b, err := vkprofile.LoadBundleFile(file)
		if err != nil {
			return nil, err
		}
		opts.Bundle = &b
	}
	return vkprofile.NewEngine(opts)
}

func readPCM16WAV(path string) ([]int16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%s is not a valid RIFF/WAVE file", path)
	}
	// Locate "data" chunk.
	pos := 12
	for pos+8 <= len(b) {
		chunkID := string(b[pos : pos+4])
		chunkLen := int(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		pos += 8
		if chunkID == "data" {
			end := pos + chunkLen
			if end > len(b) {
				end = len(b)
			}
			return dsp.PCM16BytesToInt16(b[pos:end]), nil
		}
		pos += chunkLen
		if chunkLen%2 == 1 {
			pos++
		}
	}
	return nil, fmt.Errorf("%s missing WAV data chunk", path)
}
