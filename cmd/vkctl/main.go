package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/applog"
	"github.com/fumayulaa/voicekey-go/internal/ipc"
	"github.com/fumayulaa/voicekey-go/internal/settings"
)

func main() {
	var dataDir string
	var timeoutMS int
	flag.StringVar(&dataDir, "data-dir", "", "Override VoiceKey data directory")
	flag.IntVar(&timeoutMS, "timeout-ms", 15000, "IPC RPC timeout in milliseconds")
	flag.Parse()

	if dataDir != "" {
		settings.SetDataDir(dataDir)
	}
	dir := settings.DataDir()

	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: vkctl [--data-dir DIR] [--timeout-ms N] <status|logs [--lines N] [--level INFO|WARN|ERROR] [--crash]|mics|set-mic <ID|NAME|default>|toggle|start|stop|set-channel ID [--multi a,b]|sim-tap|sim-hold [MS]|pick <1-9|tab|up|down|enter|esc>|test-wav WAV [--channel ID] [--fast]|commit-pending|dismiss-pending|stats [--period today|7d|30d|all]|history [--limit N]|history-clear [--all]|reload|restart|quit|deeplink URL>")
		os.Exit(2)
	}

	cmd := args[0]
	if cmd == "logs" {
		opts := applog.ReadLogsOptions{
			Dir:   applog.DefaultLogDir("VoiceKey"),
			Lines: 50,
		}
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--lines", "-n":
				if i+1 < len(args) {
					if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 {
						opts.Lines = v
					}
					i++
				}
			case "--level":
				if i+1 < len(args) {
					opts.MinLevel = args[i+1]
					i++
				}
			case "--crash":
				opts.CrashOnly = true
			case "--log-dir":
				if i+1 < len(args) {
					opts.Dir = args[i+1]
					i++
				}
			}
		}
		res, err := applog.ReadLogs(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "vkctl logs failed: %v\n", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()

	client := ipc.NewClient(dir)

	var method string
	var params any
	switch cmd {
	case "toggle":
		method = ipc.MethodSessionToggle
	case "start":
		method = ipc.MethodSessionStart
	case "stop":
		method = ipc.MethodSessionStop
	case "status":
		method = ipc.MethodSessionStatus
	case "mics", "list-mics":
		method = ipc.MethodMicList
	case "set-mic":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: vkctl set-mic <device-id|name-substring|default>")
			os.Exit(2)
		}
		method = ipc.MethodSettingsSetMic
		params = ipc.SetMicParams{Mic: strings.Join(args[1:], " ")}
	case "set-channel":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: vkctl set-channel <channel-id> [--multi doubao,qwen,...]")
			os.Exit(2)
		}
		p := ipc.SetChannelParams{Channel: args[1]}
		for i := 2; i < len(args); i++ {
			if args[i] == "--multi" && i+1 < len(args) {
				for _, m := range strings.Split(args[i+1], ",") {
					if m = strings.TrimSpace(m); m != "" {
						p.Multi = append(p.Multi, m)
					}
				}
				i++
			}
		}
		method = ipc.MethodSessionSetChannel
		params = p
	case "sim-tap":
		method = ipc.MethodSessionSimHot
		params = ipc.SimHotParams{Action: "tap"}
	case "sim-hold":
		holdMS := 600
		if len(args) >= 2 {
			if v, err := strconv.Atoi(args[1]); err == nil && v > 0 {
				holdMS = v
			}
		}
		method = ipc.MethodSessionSimHot
		params = ipc.SimHotParams{Action: "hold", HoldMS: holdMS}
	case "pick":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: vkctl pick <1-9|tab|up|down|enter|esc>")
			os.Exit(2)
		}
		method = ipc.MethodSessionPick
		params = ipc.PickParams{Key: strings.ToLower(strings.TrimSpace(args[1]))}
	case "test-wav":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: vkctl test-wav <sample.wav> [--channel ID] [--fast]")
			os.Exit(2)
		}
		p := ipc.TestWAVParams{WAVPath: args[1]}
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--channel":
				if i+1 < len(args) {
					p.Channel = args[i+1]
					i++
				}
			case "--fast":
				p.Fast = true
			}
		}
		method = ipc.MethodSessionTestWAV
		params = p
	case "commit-pending":
		method = ipc.MethodSessionCommitPending
	case "dismiss-pending":
		method = ipc.MethodSessionDismissPending
	case "stats":
		p := ipc.StatsSummaryParams{Period: "7d"}
		for i := 1; i < len(args); i++ {
			if args[i] == "--period" && i+1 < len(args) {
				p.Period = args[i+1]
				i++
			} else if !strings.HasPrefix(args[i], "-") {
				p.Period = args[i]
			}
		}
		method = ipc.MethodStatsSummary
		params = p
	case "history":
		p := ipc.HistoryListParams{Limit: 30}
		for i := 1; i < len(args); i++ {
			if args[i] == "--limit" && i+1 < len(args) {
				if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 {
					p.Limit = v
				}
				i++
			}
		}
		method = ipc.MethodHistoryList
		params = p
	case "history-clear":
		p := ipc.HistoryClearParams{}
		for i := 1; i < len(args); i++ {
			if args[i] == "--all" {
				p.ClearStats = true
			}
		}
		method = ipc.MethodHistoryClear
		params = p
	case "reload", "reload-plugins":
		method = ipc.MethodPluginReload
	case "restart":
		method = ipc.MethodDaemonRestart
	case "quit", "exit":
		method = ipc.MethodDaemonQuit
	case "deeplink":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: vkctl deeplink <voicekey://plugin/add?...>")
			os.Exit(2)
		}
		spec, err := ipc.ParseDeepLink(args[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "invalid deeplink: %v\n", err)
			os.Exit(2)
		}
		method = ipc.MethodPluginInstallDeeplink
		params = spec
	default:
		fmt.Fprintf(os.Stderr, "unknown vkctl subcommand: %s\n", cmd)
		os.Exit(2)
	}

	var result any
	if err := client.Call(ctx, method, params, &result); err != nil {
		fmt.Fprintf(os.Stderr, "vkctl %s failed: %v\n", cmd, err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(result)
}
