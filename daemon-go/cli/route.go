package cli

import (
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/routing"
)

// runRoute shows the routing config. The offline research tools (replay,
// reconstruct, decisionbench) are gone; recorded decisions stay in state.db.
func runRoute(argv []string) int {
	if len(argv) == 1 && argv[0] == "show" {
		return runRouteShow(os.Stdout)
	}
	return usage("advanced route show")
}

// runRouteShow prints the routing config the daemon would run: the
// effective config after every degradation, then each setting that was
// ignored, then the warnings. API keys are reported as set or not.
func runRouteShow(w io.Writer) int {
	cfg, err := config.Load()
	if err != nil {
		return fatal(err)
	}
	router, warnings := routing.NewRouterOrStatic(cfg.Routing, nil)
	printRouting(w, router.Config(), cfg.Routing, append(cfg.Warnings, warnings...))
	return 0
}

// printRouting prints effective, then what requested asked for that
// effective does not run, then warnings (which also name settings dropped
// while loading, before requested was built).
func printRouting(w io.Writer, effective, requested config.RouterConfig, warnings []string) {
	keyState := func(m config.RouterModel) string {
		if m.APIKey == "" {
			return "no key"
		}
		return "key set"
	}
	clefState := func(c config.RouterClef) string {
		if c.AccountID == "" {
			return keyState(c.RouterModel) + ", no account id"
		}
		return keyState(c.RouterModel) + ", account id set"
	}
	shadows := "none"
	if len(effective.ShadowArms) > 0 {
		var parts []string
		for _, arm := range effective.ShadowArms {
			n := effective.SampleEvery[arm]
			if n == 0 {
				n = 1
			}
			parts = append(parts, fmt.Sprintf("%s (every %d)", arm, n))
		}
		shadows = strings.Join(parts, ", ")
	}
	fmt.Fprintln(w, "effective routing (what the daemon runs)")
	fmt.Fprintf(w, "  strategy     %s\n", effective.Strategy)
	fmt.Fprintf(w, "  record       %t (ask text %t)\n", effective.Record, effective.RecordText)
	fmt.Fprintf(w, "  shadow arms  %s\n", shadows)
	fmt.Fprintf(w, "  timeout      %gs\n", effective.TimeoutSeconds)
	fmt.Fprintf(w, "  service targets allowed  %t\n", effective.AllowServiceTargets)
	fmt.Fprintf(w, "  human targets allowed    %t\n", effective.AllowHumanTargets || effective.AllowServiceTargets)
	fmt.Fprintf(w, "  jev          %s, %s\n", effective.Jev.Model, keyState(effective.Jev))
	fmt.Fprintf(w, "  frontier     %s, %s\n", effective.Frontier.Model, keyState(effective.Frontier.RouterModel))
	fmt.Fprintf(w, "  clef         %s, %s, %s\n", effective.Clef.Model, effective.Clef.FlashModel, clefState(effective.Clef))
	var ignored []string
	if requested.Strategy != effective.Strategy {
		ignored = append(ignored, fmt.Sprintf("routing.strategy %q (running %s)", requested.Strategy, effective.Strategy))
	}
	for _, arm := range requested.ShadowArms {
		if !slices.Contains(effective.ShadowArms, arm) {
			ignored = append(ignored, fmt.Sprintf("routing.shadow_arms entry %q", arm))
		}
	}
	for arm := range requested.SampleEvery {
		if _, ok := effective.SampleEvery[arm]; !ok {
			ignored = append(ignored, fmt.Sprintf("routing.sample_every key %q", arm))
		}
	}
	sort.Strings(ignored)
	if len(ignored) > 0 {
		fmt.Fprintln(w, "IGNORED (configured but not running)")
		for _, line := range ignored {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
	for _, warning := range warnings {
		fmt.Fprintf(w, "WARNING %s\n", warning)
	}
	fmt.Fprintln(w, "(the daemon reads this at startup; restart it to apply changes)")
}
