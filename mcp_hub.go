package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The tools beyond briefs and days: shared state, metrics and their sources,
// boards and widgets, and, for a token that was given admin on purpose, the
// hub itself. Each says when to use it and when not; a model that has never
// heard of Daybook reads nothing else.

// The three guides are told to a client that is listed every tool when it
// connects, and handed out with their tools by more_tools otherwise.
const (
	stateGuide = `Shared state: values every machine, project and agent of the user's agrees on, such as which project is using a shared resource. A state is named <namespace>/<key> and holds any JSON. To take something only one can have at a time (a shared sequence, a port, an environment, a slot), call claim_state: it either succeeds or tells you who holds it. Never work around a refused claim by setting the value; pick another, or tell the user who has it. Release what you claimed when the work is done.`

	metricsGuide = `Metrics: numbers over time, per project. Report a number you measured with report_metric, or a set read off a dashboard with report_snapshot. For a place Daybook should read by itself every day, propose_source with a recipe; it starts only after the user enabled it, which you cannot do for them: give them the url. A recipe never contains a credential, only the name of one.`

	boardsGuide = `Boards: pages of widgets. A widget is a query plus a way to show it and holds no data, so it keeps up by itself. When the user asks to see something ("DAU for the last 30 days as a heatmap on my home page"): look at what there is (list_metrics, describe_source), write the widget, check it with preview_widget and read the table it returns against what was asked, correct it if needed, then create_widget onto the board. To change how something is shown, update_widget the same one. The home board is board_home.`

	hubInstructions = `

Beyond briefs, Daybook keeps three more things for the user, each behind its own scope (a tool you cannot see is one your token was not given):

` + stateGuide + `

` + metricsGuide + `

` + boardsGuide
)

var (
	stateNameSchema = schemaString("The state's name, <namespace>/<key>, e.g. shared-sequence/Q. Letters, digits, dots, dashes and underscores.")
	sourceRefSchema = schemaString("The source's id (src_…) or its name.")
	anyJSON         = map[string]any{"description": "Any JSON value."}
	intSchema       = func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	boolSchema      = func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	numSchema       = func(desc string) map[string]any { return map[string]any{"type": "number", "description": desc} }
	objSchema       = func(desc string) map[string]any { return map[string]any{"type": "object", "description": desc} }
)

func metricQueryProps() props {
	return props{
		"metric":   schemaString("The metric's name, as list_metrics prints it."),
		"project":  schemaString("The project it belongs to; empty for one that belongs to none."),
		"range":    schemaString("How far back: 7d, 12w, 6m, 1y or all. Default 30d."),
		"from":     schemaString("YYYY-MM-DD, instead of range."),
		"to":       schemaString("YYYY-MM-DD. Default today."),
		"bucket":   map[string]any{"type": "string", "enum": []string{"day", "week", "month", "raw"}, "description": "One value per day (default), week or month; raw is every point."},
		"agg":      map[string]any{"type": "string", "enum": []string{"last", "sum", "avg", "min", "max"}, "description": "Which value stands for a bucket. Default last: right for a level such as DAU; use sum for counts that add up."},
		"weekdays": schemaList(intSchema("1 Monday … 7 Sunday"), "Only these days of the week, e.g. [1,2,3,4,5] for working days."),
		"name":     schemaString("What to call it in a chart's legend."),
	}
}

var extractSchema = schemaObject(props{
	"label":  schemaString("What the number is called on the card, e.g. DAU."),
	"path":   schemaString("Into a JSON answer: $.data.dau · $.rows[0].n · $.rows[-1].n · $[\"odd key\"] · $.rows[name=dau].value · $.rows[*].n | sum (also count avg min max first last)."),
	"regex":  schemaString("Into a text or HTML answer: the first group, or the whole match, is the number."),
	"unit":   schemaString("Its unit, e.g. % or ms."),
	"metric": schemaString("The metric's name; the label, written plainly, when left out."),
}, "label")

func sourceProps() props {
	return props{
		"name":       schemaString("What the source is called, e.g. \"Project A dashboard\"."),
		"project":    schemaString("The project its numbers belong to."),
		"kind":       map[string]any{"type": "string", "enum": sourceKinds, "description": "url_json: an address that answers JSON, read with paths. url_text: a page, read with regexes. command: the name of a command the user approved on the runner (metric_cmds). push: nothing is read; you report the numbers with report_snapshot."},
		"runner":     schemaString("hub (default): the hub reads it, which works for addresses on the public internet. Or the name of one of the user's devices, which reads it from inside its own network, with credentials that stay on it."),
		"schedule":   schemaString("daily HH:MM (default daily 08:00), hourly, or manual."),
		"source_url": schemaString("The page a person opens to see the detail. The card links there."),
		"recipe": schemaObject(props{
			"endpoint": schemaString("The address to ask. Look for the JSON API behind a dashboard first; a page read with regexes breaks more easily."),
			"method":   map[string]any{"type": "string", "enum": []string{"GET", "POST"}},
			"headers":  objSchema("Request headers. A credential is written as {env:NAME}, e.g. {\"Authorization\": \"Bearer {env:DAYBOOK_STATS_TOKEN}\"}; the user sets the value on the runner with `daybook secret set NAME`. Never put a secret itself here."),
			"body":     schemaString("For POST: the request body."),
			"command":  schemaString("For kind command: the name of the approved command."),
			"args":     schemaList(schemaString("A plain word."), "For kind command: arguments passed to it."),
			"extract":  schemaList(extractSchema, "The numbers to take from the answer."),
		}),
		"privacy": schemaObject(props{"upload": map[string]any{"type": "string", "enum": []string{"stats_only", "raw"}, "description": "stats_only keeps the numbers. raw also keeps each day's answer, so that a number not asked for today can be read out of old days later (backfill_metric)."}}),
	}
}

func widgetProps() props {
	return props{
		"title":    schemaString("What it shows, e.g. \"Project A: DAU, last 30 days\"."),
		"renderer": map[string]any{"type": "string", "enum": renderers, "description": rendererHelp},
		"data_query": map[string]any{"type": "object", "description": "What to look up, one of: a metric ({\"metric\": \"dau\", \"project\": \"project-a\", \"range\": \"30d\"}), several ({\"series\": [{\"metric\": \"dau\"}, {\"metric\": \"signups\"}], \"range\": \"12w\", \"bucket\": \"week\"}), " +
			"a metric source ({\"source_id\": \"src_…\"}), or shared state ({\"state\": \"<namespace>\"}). A metric query also takes bucket, agg, from, to and weekdays, as query_series does. Leave it out for a widget whose content is all in its spec."},
		"spec": objSchema("How to show it; depends on the renderer. For a chart, the short form {\"type\": \"line|area|bar|scatter|heatmap|calendar|pie\"} is usually enough."),
	}
}

var settingSecretRe = regexp.MustCompile(`(?i)((?:key|token|secret|password|passwd)[a-z_]*=)\S+`)

func hubTools() []mcpTool {
	return []mcpTool{
		// ---- state ----
		{
			Name: "list_states", Title: "List shared state",
			Description: "List the shared state: every value and who holds what, or one namespace of it. Use it to see what is taken before choosing a resource.",
			Scopes:      []string{"state:read"}, ReadOnly: true,
			Schema: schemaObject(props{"namespace": schemaString("Only this namespace, e.g. shared-sequence.")}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Namespace string `json:"namespace"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				return map[string]any{"states": listStates(in.Namespace), "url": c.base + "/boards"}, nil
			},
		},
		{
			Name: "get_state", Title: "Look up one state",
			Description: "Read one state: its value, who holds it and since when, and the last changes to it.",
			Scopes:      []string{"state:read"}, ReadOnly: true,
			Schema: schemaObject(props{"name": stateNameSchema}, "name"),
			Also:   []string{"namespace", "key"},
			Run: func(c *mcpCall) (any, error) {
				ns, key, err := stateArg(c)
				if err != nil {
					return nil, err
				}
				e, err := getState(ns, key)
				if err != nil {
					return nil, err
				}
				hist, _ := stateHistory(ns, key, 10)
				return map[string]any{"state": e, "held": e.held(), "history": hist}, nil
			},
		},
		{
			Name: "claim_state", Title: "Claim something only one can hold",
			Description: "Take a shared resource for one holder: a sequence, a port, an environment, a slot. Only one holder has it at a time, whatever machine they are on. " +
				"If somebody else holds it the answer is claimed: false with who holds it and since when; then pick another or tell the user, and do not set the value instead. " +
				"Claiming again as the same holder keeps it. Release it with release_state when the work is done.",
			Scopes: []string{"state:write"}, Idempotent: true,
			Schema: schemaObject(props{
				"name":        stateNameSchema,
				"by":          schemaString("Who holds it: usually the project, e.g. project-x. The same name releases it later."),
				"note":        schemaString("What for, in a line: the next person who wants it reads this."),
				"value":       anyJSON,
				"project":     schemaString("The project it belongs to."),
				"ttl_minutes": intSchema("Let go by itself after this many minutes. Leave out to hold it until released."),
			}, "name", "by"),
			Also: []string{"namespace", "key"},
			Run: func(c *mcpCall) (any, error) {
				ns, key, err := stateArg(c)
				if err != nil {
					return nil, err
				}
				var in StateInput
				if err := c.into(&in); err != nil {
					return nil, err
				}
				in.Force = false
				e, already, err := claimState(ns, key, in, stateWho{by: c.by})
				if ce, ok := err.(*CLIError); ok && ce.HTTP == 409 {
					held, _ := getState(ns, key)
					return map[string]any{"claimed": false, "held_by": held.ClaimedBy, "held_since": held.ClaimedAt, "note": held.Note, "state": held, "message": ce.Msg}, nil
				}
				if err != nil {
					return nil, err
				}
				return map[string]any{"claimed": true, "already_held": already, "state": e}, nil
			},
		},
		{
			Name: "release_state", Title: "Let a claim go",
			Description: "Release a claim, naming the holder whose claim it is; only the holder's own claim is released, and the user alone can override that. " +
				"With dry_run it only says what would happen.",
			Scopes: []string{"state:write"}, Destructive: true, Idempotent: true,
			Schema: schemaObject(props{
				"name":    stateNameSchema,
				"by":      schemaString("The holder whose claim it is, exactly as it was claimed."),
				"note":    schemaString("A line to leave with it."),
				"dry_run": boolSchema("true: change nothing, say what would happen."),
			}, "name", "by"),
			Also: []string{"namespace", "key"},
			Run: func(c *mcpCall) (any, error) {
				ns, key, err := stateArg(c)
				if err != nil {
					return nil, err
				}
				var in struct {
					StateInput
					DryRun bool `json:"dry_run"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				in.Force = false
				if in.DryRun {
					e, err := getState(ns, key)
					if err != nil {
						return nil, err
					}
					switch {
					case !e.held():
						return map[string]any{"dry_run": true, "would_release": false, "reason": "nobody holds it", "state": e}, nil
					case e.ClaimedBy != strings.TrimSpace(in.By):
						return map[string]any{"dry_run": true, "would_release": false, "reason": "it is held by " + e.ClaimedBy + ", not by " + in.By, "state": e}, nil
					}
					return map[string]any{"dry_run": true, "would_release": true, "state": e}, nil
				}
				e, err := releaseState(ns, key, in.StateInput, stateWho{by: c.by})
				if err != nil {
					return nil, err
				}
				return map[string]any{"released": true, "state": e}, nil
			},
		},
		{
			Name: "set_state", Title: "Write a state's value",
			Description: "Write a value every machine and agent of the user's will see: a note of what an environment is on, a counter, a flag. " +
				"It does not take or release a claim; for a resource only one can use at a time, use claim_state.",
			Scopes: []string{"state:write"},
			Schema: schemaObject(props{
				"name":       stateNameSchema,
				"value":      anyJSON,
				"note":       schemaString("A line of explanation."),
				"project":    schemaString("The project it belongs to."),
				"if_version": intSchema("The version you read. The write is refused if it changed since."),
			}, "name", "value"),
			Also: []string{"namespace", "key"},
			Run: func(c *mcpCall) (any, error) {
				ns, key, err := stateArg(c)
				if err != nil {
					return nil, err
				}
				var in StateInput
				if err := c.into(&in); err != nil {
					return nil, err
				}
				e, err := setState(ns, key, in, stateWho{by: c.by})
				if err != nil {
					return nil, err
				}
				return map[string]any{"state": e}, nil
			},
		},
		{
			Name: "state_history", Title: "Who held or changed a state",
			Description: "The changes to one state, newest first: who claimed it, released it, set it, and when. For \"who used this before\".",
			Scopes:      []string{"state:read"}, ReadOnly: true,
			Schema: schemaObject(props{"name": stateNameSchema, "limit": intSchema("At most this many. Default 30.")}, "name"),
			Also:   []string{"namespace", "key"},
			Run: func(c *mcpCall) (any, error) {
				ns, key, err := stateArg(c)
				if err != nil {
					return nil, err
				}
				var in struct {
					Limit int `json:"limit"`
				}
				_ = c.into(&in)
				if in.Limit <= 0 || in.Limit > 500 {
					in.Limit = 30
				}
				hist, err := stateHistory(ns, key, in.Limit)
				if err != nil {
					return nil, err
				}
				return map[string]any{"history": hist}, nil
			},
		},

		// ---- metrics ----
		{
			Name: "list_metrics", Title: "List the metrics",
			Description: "Every metric there are numbers for: its project, name, unit, latest value and how far back it goes. Start here before querying or charting.",
			Scopes:      []string{"metrics:read"}, ReadOnly: true,
			Schema: schemaObject(props{"project": schemaString("Only this project's.")}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Project string `json:"project"`
				}
				_ = c.into(&in)
				return map[string]any{"metrics": listMetrics(in.Project)}, nil
			},
		},
		{
			Name: "query_series", Title: "A metric over time",
			Description: "The values of one metric over a period, one per day, week or month, with the latest value, the one before it and the change. For answering \"how is X doing\" and for checking data before charting it.",
			Scopes:      []string{"metrics:read"}, ReadOnly: true,
			Schema: schemaObject(metricQueryProps(), "metric"),
			Run: func(c *mcpCall) (any, error) {
				var q WidgetQuery
				if err := c.into(&q.MetricQuery); err != nil {
					return nil, err
				}
				if err := cleanMetricQuery(&q.MetricQuery); err != nil {
					return nil, err
				}
				res, err := querySeries(SeriesQuery{Project: q.Project, Metric: q.Metric, Range: q.Range, From: q.From, To: q.To, Bucket: q.Bucket, Agg: q.Agg})
				if err != nil {
					return nil, err
				}
				if len(q.Weekdays) > 0 {
					sets, _ := q.datasets()
					res.Points = sets[0].Points
					if res.Points == nil {
						res.Points = []SeriesPoint{}
					}
					res.Summary = summarize1(res.Points)
				}
				return res, nil
			},
		},
		{
			Name: "report_metric", Title: "Report a number",
			Description: "File a value of a metric: something you measured or were told (a build time, a count, today's signups). One value, or several as points. " +
				"For a set of numbers read off one dashboard, use report_snapshot instead, so they get a card.",
			Scopes: []string{"metrics:write"},
			Schema: schemaObject(props{
				"metric":  schemaString("The metric's name, short and plain, e.g. dau, build_seconds. The same name every time."),
				"value":   numSchema("The number."),
				"project": schemaString("The project it belongs to."),
				"unit":    schemaString("Its unit, e.g. % or ms."),
				"ts":      schemaString("When it was measured, RFC 3339. Default now."),
				"points":  schemaList(objSchema("{metric, value, project, unit, ts}"), "Several values at once, instead of the fields above."),
			}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Point
					Points []Point `json:"points"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				points := in.Points
				if len(points) == 0 {
					points = []Point{in.Point}
				}
				n, err := reportPoints(points, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"stored": n}, nil
			},
		},
		{
			Name: "list_sources", Title: "List the metric sources",
			Description: "The places numbers come from: each with how fresh it is (ok, stale, error, waiting, or proposed and not yet enabled by the user) and its latest numbers.",
			Scopes:      []string{"metrics:read"}, ReadOnly: true,
			Schema: schemaObject(props{"project": schemaString("Only this project's.")}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Project string `json:"project"`
				}
				_ = c.into(&in)
				out := []map[string]any{}
				for _, card := range sourceCards(in.Project) {
					out = append(out, sourceBrief(card))
				}
				return map[string]any{"sources": out, "url": c.base + "/boards"}, nil
			},
		},
		{
			Name: "describe_source", Title: "One source in full",
			Description: "Everything about one metric source: its recipe, when it last worked and why it failed, its latest numbers, the metrics they feed with their recent values, and, when it keeps its answers, the shape of the latest one. Read this before charting a source's numbers or repairing its recipe.",
			Scopes:      []string{"metrics:read"}, ReadOnly: true,
			Schema: schemaObject(props{"source": sourceRefSchema}, "source"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Source string `json:"source"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				src, err := findMetricSource(in.Source)
				if err != nil {
					return nil, err
				}
				card := sourceCard(src, time.Now())
				res := map[string]any{"source": src, "freshness": card.Freshness, "secrets_named": card.Secrets, "days_kept": card.Days, "stats": card.Stats}
				recent := map[string]any{}
				for _, st := range card.Stats {
					if s, err := querySeries(SeriesQuery{Project: src.Project, Metric: st.Metric, Range: "14d"}); err == nil {
						recent[st.Metric] = s.Points
					}
				}
				res["recent"] = recent
				if snap, ok := latestSnapshot(src.ID, ""); ok && len(snap.Raw) > 0 {
					res["raw_shape"] = shapeOf(snap.Raw)
				}
				if !src.Enabled && src.Kind != "push" {
					res["waits_for_user"] = c.base + "/boards"
				}
				return res, nil
			},
		},
		{
			Name: "query_snapshots", Title: "A source's readings by day",
			Description: "The daily readings of one source, newest first. With raw: true, also what the source answered on those days, where that was kept.",
			Scopes:      []string{"metrics:read"}, ReadOnly: true,
			Schema: schemaObject(props{
				"source": sourceRefSchema, "from": schemaString("YYYY-MM-DD."), "to": schemaString("YYYY-MM-DD."),
				"limit": intSchema("At most this many days. Default 14."), "raw": boolSchema("Include the kept answers."),
			}, "source"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Source, From, To string
					Limit            int
					Raw              bool
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				src, err := findMetricSource(in.Source)
				if err != nil {
					return nil, err
				}
				if in.Limit <= 0 {
					in.Limit = 14
				}
				if in.Raw {
					in.Limit = min(in.Limit, 5)
				}
				return map[string]any{"source_id": src.ID, "snapshots": querySnapshots(src.ID, in.From, in.To, in.Limit, in.Raw)}, nil
			},
		},
		{
			Name: "report_snapshot", Title: "File today's numbers of a dashboard",
			Description: "File the key numbers you read off a dashboard or a report, as today's reading of a source. They become a card with each number's change since the last reading, and a point of each metric, so a trend builds up even where the dashboard only shows the present. " +
				"Name the source the same way every time; one is made if there is none. Give source_url so the card links to the detail.",
			Scopes: []string{"metrics:write"},
			Schema: schemaObject(props{
				"source":     schemaString("The source's name, e.g. \"Project A dashboard\", or its id."),
				"stats":      schemaList(schemaObject(props{"label": schemaString("What the number is."), "value": numSchema("The number."), "unit": schemaString("Its unit."), "text": schemaString("Instead of value, when it is not a number.")}, "label"), "The numbers."),
				"summary":    schemaString("One sentence on what they say."),
				"source_url": schemaString("Where the detail is."),
				"series":     schemaList(objSchema(`{"label": "DAU", "points": [["2026-12-23", 12001], ["2026-12-24", 12345]]}`), "Dated values the dashboard shows, to fill in the past."),
			}, "source"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Snapshot
					SourceRef string `json:"source"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				in.Snapshot.Captured, in.Snapshot.Raw = time.Time{}, nil
				res, err := reportSnapshot(in.SourceRef, in.Snapshot, c.by)
				if err != nil {
					return nil, err
				}
				res["url"] = c.base + "/boards"
				return res, nil
			},
		},
		{
			Name: "propose_source", Title: "Propose a place to read numbers from",
			Description: "Describe a place Daybook should read numbers from by itself, on a schedule: an address plus which numbers to take from its answer. " +
				"Find the JSON API behind the dashboard if there is one. The answer includes a trial reading where that is harmless, so you can correct the recipe. " +
				"The source starts only when the user enabled it: tell them, and give them the url. To repair a source whose recipe stopped working, pass source_id; a changed recipe waits for the user again. " +
				"A source inside a private network is read by one of the user's devices (runner), never by the hub.",
			Scopes: []string{"metrics:write"},
			Schema: func() map[string]any {
				p := sourceProps()
				p["source_id"] = schemaString("To change an existing source instead of making one.")
				return schemaObject(p)
			}(),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					SourceInput
					ID string `json:"source_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				id := ""
				if in.ID != "" {
					old, err := findMetricSource(in.ID)
					if err != nil {
						return nil, err
					}
					id = old.ID
				}
				src, err := saveMetricSource(id, in.SourceInput, c.by)
				if err != nil {
					return nil, err
				}
				res := map[string]any{"source": src, "enabled": src.Enabled, "trial": previewSource(loadConfig(), src)}
				if !src.Enabled {
					res["waits_for_user"] = "The user enables it on " + c.base + "/boards (Sources), after reading what it fetches. You cannot enable it for them."
					if names := src.Recipe.secretNames(); len(names) > 0 {
						res["secrets_to_set"] = "On " + src.Runner + ", the user runs `daybook secret set " + names[0] + "` for each of: " + strings.Join(names, ", ")
					}
				}
				return res, nil
			},
		},
		{
			Name: "enable_source", Title: "Has the user enabled a source",
			Description: "Whether a proposed source is enabled yet, and where the user does it. Enabling is the user's own click, because from then on the hub or a device of theirs fetches an address on a schedule; this tool never does it for them.",
			Scopes:      []string{"metrics:write"}, ReadOnly: true,
			Schema: schemaObject(props{"source": sourceRefSchema}, "source"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Source string `json:"source"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				src, err := findMetricSource(in.Source)
				if err != nil {
					return nil, err
				}
				res := map[string]any{"source_id": src.ID, "enabled": src.Enabled, "freshness": src.freshness(time.Now())}
				if !src.Enabled {
					res["waits_for_user"] = c.base + "/boards"
				}
				if src.LastRun.Status == "error" {
					res["last_error"] = src.LastRun.Error
				}
				return res, nil
			},
		},
		{
			Name: "backfill_metric", Title: "Read another number out of old days",
			Description: "For a source that keeps its answers (privacy.upload raw): read a number that was not asked for at the time out of every kept day, and file it as a metric. Days that already have a value are left alone.",
			Scopes:      []string{"metrics:write"},
			Schema: schemaObject(props{
				"source": sourceRefSchema, "label": schemaString("What the number is."), "path": schemaString("Into the kept JSON, as in a recipe."),
				"regex": schemaString("Into kept text, as in a recipe."), "metric": schemaString("The metric's name."), "unit": schemaString("Its unit."),
			}, "source", "label"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Extract
					Source string `json:"source"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				n, err := backfillMetric(in.Source, in.Extract, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"stored": n, "metric": in.Extract.Metric}, nil
			},
		},

		// ---- boards ----
		{
			Name: "list_boards", Title: "List the boards",
			Description: "The user's boards. board_home is shown at the top of their home page; a board with a project is shown on that project's page.",
			Scopes:      []string{"boards:read"}, ReadOnly: true,
			Schema: schemaObject(props{}),
			Run: func(c *mcpCall) (any, error) {
				list := boardListOn(c.tok.Area)
				for _, b := range list {
					b["url"] = c.base + "/board/" + fmt.Sprint(b["id"])
				}
				return map[string]any{"boards": list}, nil
			},
		},
		{
			Name: "get_board", Title: "One board with its widgets",
			Description: "A board: its widgets in order, each as it is defined (so you can change it) and with what it shows right now, as numbers.",
			Scopes:      []string{"boards:read"}, ReadOnly: true,
			Schema: schemaObject(props{"board_id": schemaString("The board's id. Default board_home.")}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID string `json:"board_id"`
				}
				_ = c.into(&in)
				s := loadBoards()
				b, ok := s.board(in.ID)
				if !ok {
					return nil, noBoard(in.ID)
				}
				widgets := []map[string]any{}
				for _, p := range b.Widgets {
					if w, ok := s.widget(p.Widget); ok {
						view := widgetView(w, viewOpts{Lang: "en"})
						delete(view, "svg")
						widgets = append(widgets, map[string]any{"widget": w, "layout": p.Layout, "shows": view})
					}
				}
				return map[string]any{"id": b.ID, "title": b.Title, "project": b.Project, "widgets": widgets, "url": c.base + "/board/" + b.ID}, nil
			},
		},
		{
			Name: "preview_widget", Title: "Check a widget before saving it",
			Description: "Check a widget and see what it would show, without saving anything. What is wrong with it is said plainly; correct it and call again. " +
				"For a chart the answer holds the numbers behind it as a table: read them against what the user asked for (the right metric, the right period, the right grouping) before you save. " +
				"With widget_id it previews a change to that widget.",
			Scopes: []string{"boards:write"}, ReadOnly: true,
			Schema: func() map[string]any {
				p := widgetProps()
				p["widget_id"] = schemaString("Preview a change to this widget; fields left out stay as they are.")
				p["include_svg"] = boolSchema("Also return a chart's drawing as SVG text.")
				return schemaObject(p)
			}(),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					WidgetInput
					ID  string `json:"widget_id"`
					SVG bool   `json:"include_svg"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				res, err := previewWidget(in.ID, in.WidgetInput, viewOpts{Width: 640, Lang: "en", Standalone: true})
				if err != nil {
					return nil, err
				}
				if view, ok := res["view"].(map[string]any); ok && !in.SVG {
					delete(view, "svg")
				}
				return res, nil
			},
		},
		{
			Name: "create_widget", Title: "Make a widget",
			Description: "Make a widget and, with board_id, put it on a board. Preview it first. The widget holds no data: it reads it anew every time it is shown, so there is nothing to refresh. Give the user the url.",
			Scopes:      []string{"boards:write"}, Idempotent: true,
			Schema: func() map[string]any {
				p := widgetProps()
				p["board_id"] = schemaString("Put it on this board, e.g. board_home, or board_<project> for a project's own. Without it the widget is kept but shown nowhere.")
				p["layout"] = schemaObject(props{"w": intSchema("Columns wide, 1 to 4. A phone shows one column."), "h": intSchema("Rows high, 1 to 4.")})
				p["idempotency_key"] = schemaString("Any string unique to this request, so that a retry does not make it twice.")
				return schemaObject(p, "title", "renderer")
			}(),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					WidgetInput
					Board  string  `json:"board_id"`
					Layout *Layout `json:"layout"`
					Key    string  `json:"idempotency_key"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				in.IfVersion = 0
				if id, ok := idemLookup("widget", c.by, in.Key); ok {
					if w, ok := loadBoards().widget(id); ok {
						return map[string]any{"created": false, "widget": w, "url": c.base + "/boards"}, nil
					}
				}
				w, notes, err := saveWidget("", in.WidgetInput, c.by)
				if err != nil {
					return nil, err
				}
				idemRemember("widget", c.by, in.Key, w.ID)
				res := map[string]any{"created": true, "widget": w, "notes": notes, "url": c.base + "/boards"}
				if in.Board != "" {
					p := Placement{Widget: w.ID}
					if in.Layout != nil {
						p.Layout = *in.Layout
					}
					b, err := saveBoard(in.Board, BoardInput{Add: []Placement{p}}, c.by)
					if err != nil {
						return nil, err
					}
					res["board_id"], res["url"] = b.ID, c.base+"/board/"+b.ID
				}
				return res, nil
			},
		},
		{
			Name: "update_widget", Title: "Change a widget",
			Description: "Change a widget: only the fields you send change. This is how \"make it a line chart\" or \"working days only\" is done: the same widget, a different spec or query.",
			Scopes:      []string{"boards:write"},
			Schema: func() map[string]any {
				p := widgetProps()
				p["widget_id"] = schemaString("The widget's id.")
				p["if_version"] = intSchema("The version you read. The change is refused if it changed since.")
				return schemaObject(p, "widget_id")
			}(),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					WidgetInput
					ID string `json:"widget_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				w, notes, err := saveWidget(in.ID, in.WidgetInput, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"widget": w, "notes": notes}, nil
			},
		},
		{
			Name: "delete_widget", Title: "Remove a widget",
			Description: "Take a widget off every board and put it away. The user can bring it back for a month. With dry_run it only says where the widget is shown.",
			Scopes:      []string{"boards:write"}, Destructive: true,
			Schema: schemaObject(props{"widget_id": schemaString("The widget's id."), "dry_run": boolSchema("true: change nothing, say what would happen.")}, "widget_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID     string `json:"widget_id"`
					DryRun bool   `json:"dry_run"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				s := loadBoards()
				w, ok := s.widget(in.ID)
				if !ok {
					return nil, noWidget(in.ID)
				}
				on := []string{}
				for _, b := range s.Boards {
					for _, p := range b.Widgets {
						if p.Widget == w.ID {
							on = append(on, b.ID)
						}
					}
				}
				if in.DryRun {
					return map[string]any{"dry_run": true, "would_remove": w.Title, "shown_on": on}, nil
				}
				if err := deleteWidget(w.ID, c.by); err != nil {
					return nil, err
				}
				return map[string]any{"removed": true, "was_on": on, "kept_until": time.Now().AddDate(0, 0, 30).Format(dateFmt)}, nil
			},
		},
		{
			Name: "update_board", Title: "Arrange a board",
			Description: "Make a board, or change its title and what is on it. Send widgets for the whole arrangement in order, or add and remove for single widgets. A board with a project is shown on that project's page.",
			Scopes:      []string{"boards:write"}, Idempotent: true,
			Schema: schemaObject(props{
				"board_id": schemaString("The board's id, e.g. board_home, board_project-a. One that does not exist is made."),
				"title":    schemaString("Its title."),
				"project":  schemaString("The project whose page shows it."),
				"area":     map[string]any{"type": "string", "enum": []string{areaWork, areaLife, ""}, "description": "The side of the user's life the board belongs to, when that is plain: work or life. Leave it out when unsure."},
				"widgets":  schemaList(objSchema(`{"widget_id": "w_…", "layout": {"w": 2, "h": 2}}`), "The whole arrangement, in order."),
				"add":      schemaList(objSchema(`{"widget_id": "w_…", "layout": {"w": 2, "h": 2}}`), "Widgets to put on it, after what is there."),
				"remove":   schemaList(schemaString("A widget id."), "Widgets to take off it; they are kept."),
			}, "board_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					BoardInput
					ID string `json:"board_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				b, err := saveBoard(in.ID, in.BoardInput, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"board": b, "url": c.base + "/board/" + b.ID}, nil
			},
		},

		// ---- the hub itself: for a token given admin on purpose ----
		{
			Name: "list_devices", Title: "The user's machines",
			Description: "The machines that send to this hub: when each was last heard from, what it gathers, and what it can be asked to do.",
			Scopes:      []string{"admin:read"}, ReadOnly: true,
			Schema: schemaObject(props{}),
			Run: func(c *mcpCall) (any, error) {
				return map[string]any{"devices": devicesInfo(), "can_be_asked": askedKinds()}, nil
			},
		},
		{
			Name: "device_status", Title: "One machine and its jobs",
			Description: "One device: when it was last heard from, the state of each thing it gathers, and the jobs asked of it lately.",
			Scopes:      []string{"admin:read"}, ReadOnly: true,
			Schema: schemaObject(props{"device": schemaString("The device's name.")}, "device"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Device string `json:"device"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				for _, d := range devicesInfo() {
					if d["name"] == in.Device {
						jobs := []map[string]any{}
						for _, j := range recentJobs(200) {
							if j["device_id"] == in.Device && len(jobs) < 20 {
								jobs = append(jobs, j)
							}
						}
						return map[string]any{"device": d, "jobs": jobs}, nil
					}
				}
				return nil, fail("list_devices", "there is no device %q.", in.Device)
			},
		},
		{
			Name: "create_collector_job", Title: "Ask a machine to do something",
			Description: "Ask one of the user's machines to do one of a short list of things: gather and send now (collect.now), list the git repositories under a folder (source.discover), start reading repositories or folders (source.enable), change one of its collection settings (collector.config), install the newest Daybook release (collector.update: that machine fetches and verifies it itself, you choose only the moment). " +
				"There is no job that runs a command. The job waits until the machine is online; the ones that touch the machine run only after the person there allowed it, on a dialog or in a terminal. " +
				"Tell the user it is waiting for that, then read the outcome with get_job. For adding a local source: discover first, show the user what was found, then enable what they pick.",
			Scopes: []string{"admin:write"},
			Schema: schemaObject(props{
				"device":     schemaString("The device's name, from list_devices."),
				"capability": map[string]any{"type": "string", "enum": askedNames(), "description": jobHelp()},
				"params":     objSchema("What the capability needs, as its description says."),
			}, "device", "capability"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Device, Capability string
					Params             map[string]any
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				j, err := askDevice(in.Device, in.Capability, in.Params, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"job": j.public()}, nil
			},
		},
		{
			Name: "get_job", Title: "How a job went",
			Description: "One job: whether it waits for the machine to come online, for the person there to allow it, or is done, and what it brought back.",
			Scopes:      []string{"admin:read"}, ReadOnly: true,
			Schema: schemaObject(props{"job_id": schemaString("The job's id."), "wait_seconds": intSchema("Wait up to this long for it to finish, at most 50.")}, "job_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID   string `json:"job_id"`
					Wait int    `json:"wait_seconds"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				end := time.Now().Add(time.Duration(min(max(in.Wait, 0), 50)) * time.Second)
				for {
					for _, j := range loadJobs() {
						if j.ID != in.ID {
							continue
						}
						open := j.Status == jobPending || j.Status == jobAwaiting || j.Status == jobRunning
						if !open || !time.Now().Before(end) {
							return map[string]any{"job": j.public()}, nil
						}
					}
					if !time.Now().Before(end) {
						return nil, noJob(in.ID)
					}
					time.Sleep(time.Second)
				}
			},
		},
		{
			Name: "list_jobs", Title: "Jobs asked of the machines",
			Description: "The jobs asked lately, newest first, with where each stands.",
			Scopes:      []string{"admin:read"}, ReadOnly: true,
			Schema: schemaObject(props{"device": schemaString("Only this device's.")}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Device string `json:"device"`
				}
				_ = c.into(&in)
				out := []map[string]any{}
				for _, j := range recentJobs(100) {
					if in.Device == "" || j["device_id"] == in.Device {
						out = append(out, j)
					}
				}
				return map[string]any{"jobs": out}, nil
			},
		},
		{
			Name: "get_config", Title: "The hub's settings",
			Description: "The settings: each with its value, its recommended value and what it does. Read before changing one.",
			Scopes:      []string{"admin:read"}, ReadOnly: true,
			Schema: schemaObject(props{"key": schemaString("Only this setting.")}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Key string `json:"key"`
				}
				_ = c.into(&in)
				out := []map[string]any{}
				for _, k := range configKeys(loadConfig()) {
					if in.Key != "" && k.Key != in.Key {
						continue
					}
					m := map[string]any{"key": k.Key, "value": k.Value, "default": k.Default, "type": k.Type, "help": k.Help, "you_can_change_it": !protectedSetting(k.Key)}
					// A command line may have a credential written into it.
					if s, ok := k.Value.(string); ok {
						m["value"] = settingSecretRe.ReplaceAllString(s, "${1}***")
					}
					if list, ok := k.Value.([]string); ok {
						clean := make([]string, len(list))
						for i, s := range list {
							clean[i] = settingSecretRe.ReplaceAllString(s, "${1}***")
						}
						m["value"] = clean
					}
					out = append(out, m)
				}
				if len(out) == 0 {
					return nil, usageErr("", "there is no setting %q.", in.Key)
				}
				return map[string]any{"settings": out, "themes": themeIDs()}, nil
			},
		},
		{
			Name: "update_config", Title: "Change a setting",
			Description: "Change one setting: the report times, the language, the theme, how many days are re-checked, what is excluded. " +
				"Settings that decide what the hub runs or who can reach it (the AI command lines, source and metric commands, listen, the update source) are the user's alone and are refused here: tell the user to change them in Settings. With dry_run it only checks the value.",
			Scopes: []string{"admin:write"},
			Schema: schemaObject(props{
				"key":     schemaString("The setting's name, from get_config."),
				"value":   schemaString("The new value. For a list, values separated by commas."),
				"op":      map[string]any{"type": "string", "enum": []string{"set", "add", "rm"}, "description": "For list settings: replace the list (set, default), add to it, or remove from it."},
				"dry_run": boolSchema("true: check the value and change nothing."),
			}, "key", "value"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Key, Value, Op string
					DryRun         bool `json:"dry_run"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Op == "" {
					in.Op = "set"
				}
				if in.Key == "role" || in.Key == "host" || in.Key == "port" || in.Key == "shell_env" || in.Key == "update_check" {
					return nil, fail("the user changes it in Settings, or with `daybook config set`", "%s is the user's to change.", in.Key)
				}
				if protectedSetting(in.Key) {
					return nil, fail("the user changes it in Settings, or with `daybook config set`", "%s decides what the hub runs or who reaches it; it is changed only by the user.", in.Key)
				}
				release, err := lockFile("hub.lock")
				if err != nil {
					return nil, err
				}
				defer release()
				cfg := loadConfig()
				f, err := configField(&cfg, in.Key)
				if err != nil {
					return nil, err
				}
				before := fmt.Sprint(f.Interface())
				if err := configSet(&cfg, in.Key, in.Value, in.Op); err != nil {
					return nil, err
				}
				f, _ = configField(&cfg, in.Key)
				after := fmt.Sprint(f.Interface())
				if in.DryRun {
					return map[string]any{"dry_run": true, "key": in.Key, "now": before, "would_be": after}, nil
				}
				if err := saveConfig(cfg); err != nil {
					return nil, err
				}
				_, _ = refreshSchedule(cfg, in.Key)
				audit(c.by, "config.set", in.Key, before+" → "+after)
				return map[string]any{"key": in.Key, "was": before, "now": after}, nil
			},
		},
		{
			Name: "generate_report", Title: "Have a day's report written again",
			Description: "Collect a day's material again and have its report written. It runs in the background and takes a minute or more; read the result with get_day. A report the user edited is added to, not replaced, unless force is true.",
			Scopes:      []string{"admin:write"},
			Schema: schemaObject(props{
				"date":  schemaString("YYYY-MM-DD, or today, yesterday. Default today."),
				"force": boolSchema("Write it anew even if nothing changed, replacing a report the user did not edit."),
			}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Date  string
					Force bool
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := parseDate(in.Date)
				if err != nil {
					return nil, err
				}
				if err := requireHub(loadConfig()); err != nil {
					return nil, err
				}
				args := []string{"build", date, "--json"}
				if in.Force {
					args = append(args, "--force")
				}
				cmd := exec.Command(selfPath(), args...)
				_ = os.MkdirAll(filepath.Join(homeDir(), "logs"), 0o755)
				if log, err := os.OpenFile(filepath.Join(homeDir(), "logs", "build.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
					cmd.Stdout, cmd.Stderr = log, log
					defer log.Close()
				}
				if err := cmd.Start(); err != nil {
					return nil, err
				}
				go func() { _ = cmd.Wait() }()
				audit(c.by, "report.generate", date, "")
				return map[string]any{"started": true, "date": date, "url": c.base + "/day/" + date, "read_it_with": "get_day, in a minute or two"}, nil
			},
		},
		{
			Name: "save_theme", Title: "Make a colour theme",
			Description: "Make a colour theme for the page and switch to it: the seven colours the page is built on, once for light mode and once for dark. " +
				"Colours only. Text has to stay readable on its background, which is checked, and nothing else about the page can be changed from here. " +
				"Saving under the id of a theme of the user's replaces it, which is how one is adjusted. To switch to a theme that exists, use update_config with key theme.",
			Scopes: []string{"admin:write"},
			Schema: schemaObject(props{
				"name":  schemaString("Name shown in the theme list, in any language."),
				"id":    schemaString("Lowercase letters, digits and dashes. Made from the name when left out."),
				"light": paletteSchema("The colours in light mode."),
				"dark":  paletteSchema("The colours in dark mode."),
				"use":   boolSchema("false: save it without switching to it."),
			}, "name", "light", "dark"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Name, ID    string
					Light, Dark map[string]string
					Use         *bool
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.Name) == "" {
					return nil, usageErr("", "the theme needs a name.")
				}
				light, err := paletteOf("light", in.Light)
				if err != nil {
					return nil, err
				}
				dark, err := paletteOf("dark", in.Dark)
				if err != nil {
					return nil, err
				}
				release, err := lockFile("hub.lock")
				if err != nil {
					return nil, err
				}
				defer release()
				// The CSS is written here from the checked colours: an agent
				// never supplies a stylesheet, which could hide or disguise
				// what the page asks the user to decide.
				id, err := saveUserTheme(in.ID, strings.TrimSpace(in.Name), paletteCSS(light, dark))
				if err != nil {
					return nil, err
				}
				used := in.Use == nil || *in.Use
				if used {
					if err := useTheme(id); err != nil {
						return nil, err
					}
				}
				audit(c.by, "theme.save", id, strings.TrimSpace(in.Name))
				return map[string]any{"id": id, "in_use": used, "url": c.base + "/settings"}, nil
			},
		},
	}
}

// paletteKeys are the colours a theme sets, as an agent names them.
var paletteKeys = []string{"bg", "panel", "line", "text", "dim", "accent", "accent_soft"}

func paletteSchema(desc string) map[string]any {
	what := map[string]string{
		"bg": "page background", "panel": "sidebar and boxes", "line": "borders and dividers", "text": "body text",
		"dim": "secondary text", "accent": "links, headings and primary buttons", "accent_soft": "background of selected things",
	}
	p := props{}
	for _, k := range paletteKeys {
		p[k] = schemaString("#rrggbb: " + what[k] + ".")
	}
	s := schemaObject(p, paletteKeys...)
	s["description"] = desc
	return s
}

var hexColourRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// paletteOf checks the colours of one mode: all seven, each a plain hex
// colour, and readable where the page puts text.
func paletteOf(mode string, in map[string]string) (palette, error) {
	for k := range in {
		if !contains(paletteKeys, k) {
			return palette{}, usageErr("", "%s has no colour %q. it takes: %s.", mode, k, strings.Join(paletteKeys, ", "))
		}
	}
	for _, k := range paletteKeys {
		if !hexColourRe.MatchString(in[k]) {
			return palette{}, usageErr("e.g. #2e8b57", "%s.%s has to be a colour written as #rrggbb, not %q.", mode, k, in[k])
		}
	}
	p := palette{bg: in["bg"], panel: in["panel"], line: in["line"], text: in["text"], dim: in["dim"], accent: in["accent"], soft: in["accent_soft"]}
	if err := p.readable(); err != nil {
		return palette{}, usageErr("", "%s: %v", mode, err)
	}
	return p, nil
}

// readable says whether text can be read wherever the page puts it. A theme
// that could not be read would hide what the page tells the user.
func (p palette) readable() error {
	for _, pair := range []struct {
		fg, bg, what string
		min          float64
	}{
		{p.text, p.bg, "text on bg", 4.5},
		{p.text, p.panel, "text on panel", 4.5},
		{p.text, p.soft, "text on accent_soft", 4.5},
		{p.dim, p.bg, "dim on bg", 3},
		{p.dim, p.panel, "dim on panel", 3},
		{p.accent, p.bg, "accent on bg", 3},
		{p.accent, p.panel, "accent on panel", 3},
	} {
		if got := contrast(pair.fg, pair.bg); got < pair.min {
			return fmt.Errorf("%s has a contrast of %.1f, and needs %.1f to be read", pair.what, got, pair.min)
		}
	}
	return nil
}

// contrast is the WCAG contrast ratio of two #rrggbb colours, 1 to 21.
func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func luminance(hex string) float64 {
	var r, g, b int
	if _, err := fmt.Sscanf(strings.ToLower(hex), "#%02x%02x%02x", &r, &g, &b); err != nil {
		return 0
	}
	lin := func(v int) float64 {
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
}

func stateArg(c *mcpCall) (string, string, error) {
	var in struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Key       string `json:"key"`
	}
	if err := json.Unmarshal(orObject(c.args), &in); err != nil {
		return "", "", usageErr("check the tool's input schema", "the arguments do not fit: %v", err)
	}
	// The two halves apart are what the stored record looks like, and what
	// an agent that has seen one will send.
	if in.Name == "" && in.Namespace != "" && in.Key != "" {
		in.Name = in.Namespace + "/" + in.Key
	}
	return splitState(in.Name)
}

func orObject(raw json.RawMessage) json.RawMessage {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

func askedNames() []string {
	var out []string
	for _, k := range askedKinds() {
		out = append(out, k["capability"].(string))
	}
	return out
}

func themeIDs() []string {
	var out []string
	for _, t := range listThemes() {
		out = append(out, t.ID)
	}
	return out
}

// sourceBrief is a source as a list shows it: enough to pick one.
func sourceBrief(c SourceCard) map[string]any {
	m := map[string]any{"id": c.ID, "name": c.Name, "project": c.Project, "kind": c.Kind, "runner": c.Runner, "schedule": c.Schedule,
		"enabled": c.Enabled, "freshness": c.Freshness, "source_url": c.Link}
	if !c.LastOK.IsZero() {
		m["last_ok_at"] = c.LastOK
	}
	if c.LastRun.Status == "error" {
		m["last_error"] = c.LastRun.Error
	}
	stats := []map[string]any{}
	for _, st := range c.Stats {
		s := map[string]any{"label": st.Label, "metric": st.Metric, "unit": st.Unit}
		if st.Value != nil {
			s["value"] = *st.Value
		} else if st.Text != "" {
			s["text"] = st.Text
		}
		if st.Percent != nil {
			s["change_percent"] = *st.Percent
		}
		stats = append(stats, s)
	}
	m["stats"] = stats
	return m
}

// shapeOf describes kept JSON by its keys and the kinds of its values, a few
// levels down, without the values: enough to write a path into it.
func shapeOf(raw json.RawMessage) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "not JSON"
	}
	var walk func(v any, depth int) any
	walk = func(v any, depth int) any {
		switch x := v.(type) {
		case map[string]any:
			if depth >= 4 {
				return fmt.Sprintf("object with %d keys", len(x))
			}
			out := map[string]any{}
			n := 0
			for k, child := range x {
				if n++; n > 40 {
					out["…"] = fmt.Sprintf("%d more keys", len(x)-40)
					break
				}
				out[k] = walk(child, depth+1)
			}
			return out
		case []any:
			if len(x) == 0 {
				return "empty list"
			}
			return map[string]any{fmt.Sprintf("list of %d, each like", len(x)): walk(x[0], depth+1)}
		case string:
			if _, _, ok := parseNumber(x); ok {
				return "number as text, e.g. " + cut(x, 20)
			}
			return "text"
		case float64:
			return "number"
		case bool:
			return "true/false"
		}
		return "null"
	}
	return walk(v, 0)
}
