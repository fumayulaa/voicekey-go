package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/ipc"
	"github.com/fumayulaa/voicekey-go/internal/settings"
)

func main() {
	var dataDir string
	var timeoutMS int
	flag.StringVar(&dataDir, "data-dir", "", "Override VoiceKey data directory")
	flag.IntVar(&timeoutMS, "timeout-ms", 2000, "IPC RPC timeout in milliseconds")
	flag.Parse()

	if dataDir != "" {
		settings.SetDataDir(dataDir)
	}
	dir := settings.DataDir()

	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: vkctl [--data-dir DIR] <toggle|start|stop|status|commit-pending|dismiss-pending|reload|deeplink URL>")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()

	client := ipc.NewClient(dir)
	cmd := args[0]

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
	case "commit-pending":
		method = ipc.MethodSessionCommitPending
	case "dismiss-pending":
		method = ipc.MethodSessionDismissPending
	case "reload", "reload-plugins":
		method = ipc.MethodPluginReload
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
