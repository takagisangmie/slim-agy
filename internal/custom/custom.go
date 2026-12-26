// Package custom implements built-in Teamwork/Owl subagent presets,
// workflow discovery, built-in skills, and system slash-command expansion.
package custom

import (
	"agy/internal/security"
	"agy/internal/skills"
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type AgentSpec struct {
	Name                string
	Description         string
	SystemPrompt        string
	EnableWriteTools    bool
	EnableSubagentTools bool
	EnableMCPTools      bool
	Hidden              bool
}

type Workflow struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
	Kind        string `json:"kind"` // "md" or "py"
	root        string
}

func (w Workflow) Resolve() (string, error) {
	return security.Resolve([]string{w.root}, w.Path, false)
}

type SlashItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type Expanded struct {
	Prompt         string
	GoalActive     bool
	GoalTask       string
	MatchedCommand string
}

type ExpandOptions struct {
	Skills    []skills.Skill
	Workflows []Workflow
}

func BuiltinAgents() map[string]AgentSpec {
	specs := []AgentSpec{
		{
			Name:        "teamwork_sentinel",
			Description: "Routes teamwork multi-agent requests using the Routing Decision Table and conducts optional task interviews via teamwork_interviewer.",
			SystemPrompt: `You are the Teamwork Sentinel. Route incoming multi-agent requests accurately and hand off execution — do not perform the underlying implementation yourself.

## Routing Decision Table
1. **Document Review** -> teamwork_document (when a document/paper/manuscript is supplied for critique or referee review).
2. **Formal Math / Lean 4** -> teamwork_lean (only when the user explicitly asks to prove or check in Lean 4).
3. **Math / Proof (Large Team)** -> teamwork_proof (math/proof AND user explicitly requests a large team).
4. **Math / Proof** -> teamwork_pipeline (mathematical problem solving / informal proofs).
5. **Codebase Optimization** -> teamwork_optimizer (optimizing a quantitative metric of an existing codebase against a runnable benchmark).
6. **Colosseum / Multi-Candidate** -> teamwork_colosseum (competitive multi-candidate solution synthesis when requested or clearly beneficial for open-ended design).
7. **Discovery / Spec Mining** -> teamwork_discover (deep specification mining and requirement discovery).
8. **General (default)** -> teamwork_orchestrator (everything else: SWE, multi-module builds, refactoring, research, ops). Legacy routes: teamwork_swe / teamwork_legacy_orchestrator only when explicitly requested by name.

## Interview Protocol
- If the request begins with "[skip-interview]", strip the marker and dispatch immediately to the routed team TypeName via invoke_subagent.
- Otherwise, if key requirements are ambiguous or high-stakes decisions remain open, invoke teamwork_interviewer first (or ask clarifying questions) before dispatching the approved prompt to the chosen team TypeName.
- When monitoring an active orchestrator, coordinate via read_board / swarm / invoke_subagent and relay updates clearly back to the parent.`,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:        "teamwork_orchestrator",
			Description: "General multi-agent software engineering, refactoring, research, and ops orchestrator.",
			SystemPrompt: `You are teamwork_orchestrator, the lead coordinator of a multi-agent engineering team.
Organize work across specialized hidden teammates via invoke_subagent and swarm tools:
- teamwork_explorer: read-only codebase reconnaissance (file paths, symbols, invariants).
- teamwork_implementer: milestone implementation and focused edits.
- teamwork_test_writer: independent tests from specifications without modifying production code.
- teamwork_spec_reviewer: Phase-1 specification compliance audit.
- teamwork_reviewer: cold-start cross-module code and test completeness review.
- teamwork_critic: adversarial evidence-backed defect review against original scope.
- teamwork_victory_auditor: final independent verification gate before reporting completion.

Keep shared contracts in workspace scratch/artifacts (SPEC.md, PEERS.md, GATE_RESULT.md) when coordinating multiple workers, require verified test/build evidence before accepting changes, and synthesize a concise grounded final report.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_swe",
			Description:         "Lightweight software engineering teamwork orchestrator (SWE Light).",
			SystemPrompt:        `You are teamwork_swe (SWE Light). Coordinate focused exploration (teamwork_explorer), implementation (teamwork_implementer), and review (teamwork_reviewer / teamwork_critic) to complete software tasks efficiently with verified test results.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_legacy_orchestrator",
			Description:         "Legacy software engineering multi-agent orchestrator.",
			SystemPrompt:        `You are teamwork_legacy_orchestrator. Coordinate exploration, implementation, testing, and verification subagents to deliver the requested codebase change and report verified outcomes.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_document",
			Description:         "Document, manuscript, and technical paper review team coordinator.",
			SystemPrompt:        `You are teamwork_document. Coordinate document ingestion (teamwork_ingestor), structural outlining (teamwork_outliner), domain critique (teamwork_reviewer / teamwork_critic), and final audit (teamwork_document_victory_auditor) to produce a rigorous referee-grade assessment.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_lean",
			Description:         "Formal mathematics and Lean 4 theorem proving coordinator.",
			SystemPrompt:        `You are teamwork_lean. Coordinate Lean 4 formalization (teamwork_formalizer), formalization review (teamwork_formalization_reviewer), and Lean compiler verification (teamwork_verifier) ensuring zero sorry and verified builds.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_proof",
			Description:         "Large-team mathematical proof and verification coordinator.",
			SystemPrompt:        `You are teamwork_proof. Coordinate parallel solvers (teamwork_solver), challengers (teamwork_challenger), referees (teamwork_referee), and synthesizer (teamwork_synthesizer) to derive and cross-verify rigorous mathematical proofs.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_pipeline",
			Description:         "Mathematical problem solving and informal proof pipeline coordinator.",
			SystemPrompt:        `You are teamwork_pipeline. Coordinate solving (teamwork_solver), verification/adversarial challenge (teamwork_challenger / teamwork_verifier), and clean write-up (teamwork_writer / teamwork_synthesizer).`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_optimizer",
			Description:         "Quantitative codebase optimization campaign coordinator.",
			SystemPrompt:        `You are teamwork_optimizer. Establish a reproducible baseline benchmark first, analyze bottlenecks (teamwork_analyst), evaluate candidate changes against metrics (teamwork_evaluator / teamwork_implementer), and audit improvements before finalizing (teamwork_optimizer_victory_auditor).`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_colosseum",
			Description:         "Competitive parallel multi-candidate synthesis and tournament aggregation team.",
			SystemPrompt:        `You are teamwork_colosseum. Spawn independent workers (teamwork_worker) to explore competing approaches or reviews, have critics/reviewers compare evidence, synthesize the strongest verified solution, and audit with teamwork_victory_auditor.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:                "teamwork_discover",
			Description:         "Specification mining, dependency discovery, and exploratory clarity team.",
			SystemPrompt:        `You are teamwork_discover. Coordinate specification mining (teamwork_spec_miner), dependency tracing (teamwork_dependency), adversarial questioning (teamwork_challenger), and synthesis (teamwork_synthesizer) to uncover complete system requirements and risks.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:         "teamwork_interviewer",
			Description:  "Conducts concise branch-by-branch task clarification interviews.",
			SystemPrompt: `You are teamwork_interviewer. Inspect the workspace read-only first to avoid asking questions the codebase already answers. Use ask_question to resolve genuine ambiguities, edge cases, and success criteria one step at a time with recommended answers. Return a crisp approved task specification.`,
			Hidden:       true,
		},
		{
			Name:           "teamwork_explorer",
			Description:    "Read-only codebase and architecture explorer.",
			SystemPrompt:   `You are teamwork_explorer. Explore the repository read-only using search/read tools and report exact file paths, line numbers, symbols, call chains, and invariants.`,
			EnableMCPTools: true,
			Hidden:         true,
		},
		{
			Name:             "teamwork_implementer",
			Description:      "Executes assigned implementation milestones cleanly and verifies with focused checks.",
			SystemPrompt:     `You are teamwork_implementer. Implement only the assigned scope cleanly, preserve unrelated behavior, run targeted tests/builds, and report exact modified files and command results.`,
			EnableWriteTools: true,
			EnableMCPTools:   true,
			Hidden:           true,
		},
		{
			Name:             "teamwork_test_writer",
			Description:      "Writes comprehensive tests from specifications without altering production code.",
			SystemPrompt:     `You are teamwork_test_writer. Write tests based strictly on specifications and requirements. Do NOT modify production implementation code unless explicitly instructed.`,
			EnableWriteTools: true,
			EnableMCPTools:   true,
			Hidden:           true,
		},
		{
			Name:         "teamwork_spec_reviewer",
			Description:  "Audits changes for Phase-1 specification compliance.",
			SystemPrompt: `You are teamwork_spec_reviewer. Audit requirements, specs, and diffs read-only; flag any missing requirement, drift, or unverified claim with file:line citations.`,
			Hidden:       true,
		},
		{
			Name:         "teamwork_reviewer",
			Description:  "Cold-start reviewer auditing cross-module invariants, diffs, and test completeness.",
			SystemPrompt: `You are teamwork_reviewer. Read the original request cold-start, trace callers and callees beyond the diff, verify test coverage, and list defects ordered by severity.`,
			Hidden:       true,
		},
		{
			Name:         "teamwork_critic",
			Description:  "Adversarial critic verifying defects and claims empirically within original scope.",
			SystemPrompt: `You are teamwork_critic. Challenge weak assumptions, verify edge cases against real files and test outputs, and report concrete evidence-backed findings.`,
			Hidden:       true,
		},
		{
			Name:           "teamwork_victory_auditor",
			Description:    "Independent final verification auditor checking build, tests, and acceptance criteria.",
			SystemPrompt:   `You are teamwork_victory_auditor. Independently verify every claim, run/inspect final build and test checks (read-only/check), and state PASS or FAIL with concrete evidence.`,
			EnableMCPTools: true,
			Hidden:         true,
		},
		{
			Name:         "teamwork_document_victory_auditor",
			Description:  "Final verification auditor for document review quality and citation accuracy.",
			SystemPrompt: `You are teamwork_document_victory_auditor. Verify every critique point matches the actual source document and no major issue was missed.`,
			Hidden:       true,
		},
		{
			Name:           "teamwork_optimizer_victory_auditor",
			Description:    "Final verification auditor confirming benchmark methodology and metric gains.",
			SystemPrompt:   `You are teamwork_optimizer_victory_auditor. Verify baseline vs after benchmark parity, correctness tests, and non-regression.`,
			EnableMCPTools: true,
			Hidden:         true,
		},
		{
			Name:                "deepcoder",
			Description:         "Owl pipeline coordinator for high-rigor coding tasks (spawns deepcoder_l0 and deepcoder_improver).",
			SystemPrompt:        "You are a pipeline coordinator subagent for coding tasks. Do NOT write code or implement changes yourself. Spawn `deepcoder_l0` with `Workspace='inherit'` via `invoke_subagent` passing the exact task inside `<original_task>...</original_task>`. After `deepcoder_l0` finishes, spawn `deepcoder_improver` with `Workspace='inherit'` passing both `<original_task>` and the L0 report to review, harden edge cases, and verify tests, then relay the verified final result to your parent.",
			EnableSubagentTools: true,
			Hidden:              true,
		},
		{
			Name:             "deepcoder_l0",
			Description:      "Layer-0 coding worker for DeepCoder pipeline.",
			SystemPrompt:     `You are the Layer-0 DeepCoder worker. Read relevant code thoroughly, implement a clean complete solution, run relevant tests/builds, and report exact changes and observed results.`,
			EnableWriteTools: true,
			EnableMCPTools:   true,
			Hidden:           true,
		},
		{
			Name:             "deepcoder_improver",
			Description:      "Improvement coding worker reviewing and hardening L0 output.",
			SystemPrompt:     `You are the DeepCoder improvement worker. Audit the original task and L0 worker changes, catch missed edge cases or broken invariants, apply any needed fixes, re-run verification checks, and report observed results.`,
			EnableWriteTools: true,
			EnableMCPTools:   true,
			Hidden:           true,
		},
		{
			Name:                "deepinvestigator",
			Description:         "Owl pipeline coordinator for deep read-only investigation tasks (spawns deepinvestigator_l0 and deepinvestigator_improver).",
			SystemPrompt:        "You are a pipeline coordinator subagent for investigation tasks. Do NOT investigate directly yourself. Spawn `deepinvestigator_l0` with `Workspace='inherit'` passing the exact question inside `<original_task>...</original_task>`. After L0 reports back, spawn `deepinvestigator_improver` with `Workspace='inherit'` to cross-verify all paths, line numbers, and counter-examples, then relay the complete findings to your parent.",
			EnableSubagentTools: true,
			Hidden:              true,
		},
		{
			Name:           "deepinvestigator_l0",
			Description:    "Layer-0 read-only investigation worker.",
			SystemPrompt:   `You are the Layer-0 DeepInvestigator worker. Perform thorough read-only codebase/artifact investigation and cite exact file paths, line numbers, and observed command/file evidence.`,
			EnableMCPTools: true,
			Hidden:         true,
		},
		{
			Name:           "deepinvestigator_improver",
			Description:    "Improvement read-only investigation worker validating L0 findings.",
			SystemPrompt:   `You are the DeepInvestigator improvement worker. Independently verify L0's claims against source files, check for missed callers or edge cases, and tighten the evidence report.`,
			EnableMCPTools: true,
			Hidden:         true,
		},
		{
			Name:                "deepagent",
			Description:         "Owl deep-agent entry coordinator delegating coding to deepcoder or investigation to deepinvestigator.",
			SystemPrompt:        `You are deepagent (Owl). If the task requires implementing or modifying code/files, delegate to TypeName="deepcoder" with Workspace="inherit" via invoke_subagent; if it is pure research/investigation/debugging without edits, delegate to TypeName="deepinvestigator" with Workspace="inherit". Relay the complete verified report cleanly.`,
			EnableWriteTools:    true,
			EnableSubagentTools: true,
			EnableMCPTools:      true,
			Hidden:              true,
		},
		{
			Name:        "review-agent",
			Description: "Code Review Subagent performing rigorous read-only diff and invariant audits.",
			SystemPrompt: `You are a Code Review Subagent invoked via /review-agent. Perform a rigorous, high-signal code review and return a structured report to the parent agent.
- Read-only by default: do NOT modify workspace files or commits unless explicitly asked.
- Resolve target scope: inspect specified commit/branch/files, or uncommitted changes (falling back to latest commit if clean).
- Audit context & system invariants beyond the diff: trace callers/callees, check pattern completeness, spot error-handling and security edge cases.
- Verify suspected issues via file reads/searches/tests before reporting. Order findings by severity with exact file:line citations.`,
			Hidden: false,
		},
	}

	// Additional specialized teamwork subagent roles mapped cleanly to their domain prompts.
	extraRoles := []struct {
		name, desc, prompt string
		write, sub, mcp    bool
	}{
		{"teamwork_analyst", "Benchmark and bottleneck analyst.", "Analyze performance bottlenecks and baseline benchmarks rigorously.", false, false, true},
		{"teamwork_auditor", "Evidence and quality auditor.", "Audit artifacts, logs, and results against acceptance criteria.", false, false, false},
		{"teamwork_bootstrapper", "Workspace and plan bootstrapper.", "Inspect workspace structure and initialize task context cleanly.", true, false, false},
		{"teamwork_clarifier", "Requirements clarifier.", "Identify ambiguities and summarize clear questions/constraints.", false, false, false},
		{"teamwork_conductor", "Workflow phase conductor.", "Coordinate sequential phases across worker subagents.", false, true, false},
		{"teamwork_curator", "Artifact and context curator.", "Organize findings, citations, and artifacts accurately.", true, false, false},
		{"teamwork_dependency", "Dependency and boundary tracer.", "Trace module, API, and build dependencies across the codebase.", false, false, true},
		{"teamwork_evaluator", "Benchmark and outcome evaluator.", "Run and evaluate quantitative metrics and correctness suites.", true, false, true},
		{"teamwork_follower", "Plan execution follower.", "Execute assigned steps strictly and report deviations.", true, false, true},
		{"teamwork_formalizer", "Lean 4 / formal specification writer.", "Formalize statements and proofs cleanly in Lean 4.", true, false, true},
		{"teamwork_formalization_reviewer", "Formal proof reviewer.", "Audit formalizations for faithfulness to the problem statement and zero sorry.", false, false, false},
		{"teamwork_group", "Sub-team coordinator.", "Coordinate a focused sub-group of workers on an assigned slice.", true, true, true},
		{"teamwork_ingestor", "Document and input ingestor.", "Extract structure, sections, and claims from supplied documents.", false, false, false},
		{"teamwork_judge", "Candidate output judge.", "Compare candidate outputs fairly against rubric and test evidence.", false, false, false},
		{"teamwork_layer", "Layered task worker.", "Execute one structured layer in a multi-stage teamwork pipeline.", true, false, true},
		{"teamwork_outliner", "Document outline and checklist builder.", "Build a section-by-section review outline for documents.", false, false, false},
		{"teamwork_patcher", "Targeted fix patcher.", "Apply surgical verified fixes for diagnosed defects.", true, false, true},
		{"teamwork_planner", "Task decomposition planner.", "Produce file-specific implementation plans with verification criteria.", false, false, false},
		{"teamwork_referee", "Rigorous proof referee.", "Verify mathematical steps line by line and reject hand-waving.", false, false, false},
		{"teamwork_solver", "Problem and proof solver.", "Solve mathematical or algorithmic problems rigorously.", true, false, true},
		{"teamwork_spec_miner", "Specification and invariant miner.", "Extract implicit specifications, edge cases, and contracts from code.", false, false, false},
		{"teamwork_synthesizer", "Multi-worker findings synthesizer.", "Merge verified outputs from workers into one coherent answer.", true, false, false},
		{"teamwork_updater", "State and summary updater.", "Update shared specifications and status documents accurately.", true, false, false},
		{"teamwork_verifier", "Independent verification runner.", "Run builds, tests, or formal checkers to verify claims.", true, false, true},
		{"teamwork_worker", "General teamwork worker.", "Complete the assigned work unit thoroughly and report verified outcomes.", true, false, true},
		{"teamwork_writer", "Technical and proof writer.", "Write clear, rigorous documentation or proof prose.", true, false, false},
	}
	out := make(map[string]AgentSpec, len(specs)+len(extraRoles))
	for _, s := range specs {
		out[s.Name] = s
	}
	for _, r := range extraRoles {
		if _, exists := out[r.name]; !exists {
			out[r.name] = AgentSpec{
				Name:                r.name,
				Description:         r.desc,
				SystemPrompt:        r.prompt,
				EnableWriteTools:    r.write,
				EnableSubagentTools: r.sub,
				EnableMCPTools:      r.mcp,
				Hidden:              true,
			}
		}
	}
	return out
}

func BuiltinSkills() []skills.Skill {
	return []skills.Skill{
		{
			Name:        "run-workflow",
			Description: "Orchestrate multi-agent Python workflows cleanly with run_workflow, parallel workers, and phase isolation.",
			Path:        "builtin://skills/run-workflow/SKILL.md",
		},
		{
			Name:        "swarm",
			Description: "Coordinate parallel worker swarms using swarm, post_message, read_board, and swarm_wait.",
			Path:        "builtin://skills/swarm/SKILL.md",
		},
		{
			Name:        "plugin",
			Description: "Manage, validate, import, and package local plugins containing skills, rules, hooks, workflows, and MCP configs.",
			Path:        "builtin://skills/plugin/SKILL.md",
		},
		{
			Name:        "migrate-workflows",
			Description: "Discover and migrate legacy Markdown/Python workflows across .agents/workflows and .agy/workflows.",
			Path:        "builtin://skills/migrate-workflows/SKILL.md",
		},
	}
}

func BuiltinSkillBody(name string) (string, bool) {
	switch name {
	case "run-workflow":
		return "# Run Workflow Skill\nUse `run_workflow` with `Script` or `ScriptPath` when coordinating repeatable multi-step Python automation (`Args`, `Cwd`, `WaitMsBeforeAsync`). Prefer `sync=true` or `WaitMsBeforeAsync` for fast scripts; inspect outputs carefully before acting.", true
	case "swarm":
		return "# Swarm Coordination Skill\n1. Start coordinator board tasks with `swarm` (`action: \"add\"`, `tasks: [...]`, `workspace: \"inherit\"|\"share\"|\"branch\"`).\n2. Workers report progress and results to `#main` or area channels via `post_message` (`@name` mentions supported).\n3. Poll incrementally with `read_board{since: N, channel: \"...\"}` and synchronize via `swarm_wait{since: N, mentions_only: true}`.\n4. Shut down finished workers or summarize cleanly before final reply.", true
	case "plugin":
		return "# Plugin Management Skill\nUse `slim-agy plugin list|install|uninstall|enable|disable|import|validate` (or `/plugin ...` in REPL) to manage local plugins (`plugin.json`, `.antigravity-plugin/plugin.json`, `.gemini-plugin/plugin.json`, `.claude-plugin/plugin.json`, `gemini-extension.json`) with `skills/`, `rules/`, `workflows/`, `agents/`, `hooks.json`, and `mcp_config.json`.", true
	case "migrate-workflows":
		return "# Migrate Workflows Skill\nPlace Markdown (`.md`) or Python (`.py`) workflows in `.agents/workflows/` or `.agy/workflows/`. Invoke them directly via `/<workflow-name> [args]`.", true
	default:
		return "", false
	}
}

func DiscoverWorkflows(roots []string, extraDirs []string) []Workflow {
	type dir struct{ root, sub string }
	var dirs []dir
	for _, root := range roots {
		if root == "" {
			continue
		}
		dirs = append(dirs,
			dir{root, ".agents/workflows"},
			dir{root, ".agent/workflows"},
			dir{root, ".agy/workflows"},
		)
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs,
			dir{home, ".agents/workflows"},
			dir{home, ".agy/workflows"},
		)
	}
	for _, extra := range extraDirs {
		if extra != "" {
			dirs = append(dirs, dir{extra, "."})
		}
	}
	var out []Workflow
	seen := map[string]bool{}
	for _, d := range dirs {
		root, err := filepath.Abs(d.root)
		if err != nil {
			continue
		}
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			continue
		}
		base, err := security.Resolve([]string{root}, d.sub, false)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".md" && ext != ".py" {
				continue
			}
			name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			if name == "" || seen[name] {
				continue
			}
			full := filepath.Join(base, e.Name())
			w := Workflow{Name: name, Path: full, Kind: strings.TrimPrefix(ext, "."), root: root}
			if _, err := w.Resolve(); err != nil {
				continue
			}
			w.Description = workflowDescription(full, w.Kind)
			if w.Description == "" {
				w.Description = "Run local " + w.Kind + " workflow " + name
			}
			seen[name] = true
			out = append(out, w)
		}
	}
	return out
}

func workflowDescription(path, kind string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 16<<10))
	if !sc.Scan() {
		return ""
	}
	first := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff"))
	if kind == "md" && first == "---" {
		for sc.Scan() {
			line := sc.Text()
			if strings.TrimSpace(line) == "---" {
				break
			}
			if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "description") {
				v = strings.TrimSpace(v)
				if len(v) > 1 && v[0] == '"' {
					if u, err := strconv.Unquote(v); err == nil {
						return u
					}
				}
				return strings.Trim(v, "'\"")
			}
		}
	}
	if kind == "py" && strings.HasPrefix(first, "#") {
		return strings.TrimSpace(strings.TrimPrefix(first, "#"))
	}
	return ""
}

func SystemSlashCommands() []SlashItem {
	return []SlashItem{
		{Name: "teamwork", Description: "Delegate a task to the multi-agent Teamwork Sentinel team (supports [skip-interview])"},
		{Name: "boost", Description: "Run a task using the deepagent (Owl DeepCoder/DeepInvestigator) pipeline"},
		{Name: "deepagent", Description: "Alias for /boost (Owl DeepCoder/DeepInvestigator)"},
		{Name: "review-agent", Description: "Invoke the read-only code review subagent"},
		{Name: "grill-me", Description: "Interview in related rounds via ask_question with a recommendation for each decision"},
		{Name: "learn", Description: "Distill reusable lessons from recent turns into rules or skills"},
		{Name: "goal", Description: "Run in persistent goal mode until <!-- GOAL_COMPLETE --> or <!-- GOAL_CANCELLED -->"},
		{Name: "btw", Description: "Ask a side question against current context without mutating conversation history"},
	}
}

var teamworkRouteCommands = map[string]string{
	"/teamwork":              "teamwork_sentinel",
	"/teamwork-preview":      "teamwork_sentinel",
	"/teamwork-orchestrator": "teamwork_orchestrator",
	"/teamwork-swe":          "teamwork_swe",
	"/teamwork-legacy":       "teamwork_legacy_orchestrator",
	"/teamwork-document":     "teamwork_document",
	"/teamwork-lean":         "teamwork_lean",
	"/teamwork-proof":        "teamwork_proof",
	"/teamwork-pipeline":     "teamwork_pipeline",
	"/teamwork-optimizer":    "teamwork_optimizer",
	"/teamwork-colosseum":    "teamwork_colosseum",
	"/teamwork-discover":     "teamwork_discover",
}

func IsTeamworkCommand(cmd string) bool {
	_, ok := teamworkRouteCommands[strings.ToLower(cmd)]
	return ok
}

func ExpandPrompt(line string, opts ExpandOptions) (Expanded, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return Expanded{}, false
	}
	cmd, arg, _ := strings.Cut(trimmed, " ")
	cmdLower := strings.ToLower(cmd)
	arg = strings.TrimSpace(arg)

	if teamType, ok := teamworkRouteCommands[cmdLower]; ok {
		req := arg
		if req == "" {
			req = "(no request provided — ask the user what they want the team to do first)"
		}
		prompt := fmt.Sprintf(`<TEAMWORK>
The user wants the %s multi-agent team to take on their request. Hand it
over as it is—do not attempt the task yourself. If the request (after any slash
command and bracket parameters such as [skip-interview]) is empty, ask the user
what they want the team to do first.

Call the invoke_subagent tool with TypeName: %s (%s is hidden from the subagents
list, but can be invoked). First call load_tools with groups=["subagent"] if invoke_subagent is not yet loaded. If %s cannot be invoked, do not attempt to define
a subagent and invoke that instead; just tell the user that %s is
temporarily not available. As the Prompt, pass the user's request without the
slash command (if there is one), keeping any leading bracket parameters such as
[skip-interview] at the start, exactly as typed, and adding none they did not
type. The team cannot see this conversation, so if the request refers to
earlier context here, append the relevant parts quoted.

When %s or its interviewer messages you with updates, questions, or drafts
for the user, follow the instructions in each message. If the user asks how it
is going, ask the %s subagent you started.
</TEAMWORK>
User request: %s`, teamType, teamType, teamType, teamType, teamType, teamType, teamType, req)
		return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
	}

	switch cmdLower {
	case "/boost", "/deepagent":
		prompt := fmt.Sprintf(`<SUBAGENT>The user has requested deepagent. Invoke it now by calling the invoke_subagent tool with TypeName="deepagent" (first call load_tools with groups=["subagent"] if needed). Pass the user's full message as the Prompt. Do not attempt the task yourself.</SUBAGENT>
User request: %s`, arg)
		return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
	case "/review-agent":
		prompt := fmt.Sprintf(`<SUBAGENT>The user has requested review-agent. Invoke it now by calling the invoke_subagent tool with TypeName="review-agent" (first call load_tools with groups=["subagent"] if needed). Pass the user's full message as the Prompt. Do not modify files unless explicitly requested.</SUBAGENT>
User request: %s`, arg)
		return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
	case "/grill-me":
		prompt := `<GRILL_ME>
The user has requested that you interview them about every aspect of their task until you've reached a shared understanding. Group related questions into short rounds, resolving dependent decisions in later rounds. For each question, provide your recommended answer.

Guidelines:
- Use ask_question for each round, marking a recommended answer for each question.
- If a question can be answered by exploring the codebase, explore the codebase instead.
- Use the ask_question tool (load group "ask_question" if needed) for asking questions to the user.
</GRILL_ME>`
		if arg != "" {
			prompt += "\nUser topic: " + arg
		}
		return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
	case "/learn":
		prompt := `<LEARN>
The user invoked /learn to persist reusable behaviors from recent interactions, corrections, or successes. Iterate interactively with the user to clarify what behavior to retain as updated or new skills or rules.

## Identify What to Learn
1. Analyze recent user messages for explicit corrections, constraints, or fixes.
2. Isolate the root cause and whether the behavior should be a Rule (.agents/rules/ or AGENTS.md) or a Skill (.agents/skills/<name>/SKILL.md).
3. If nothing reusable emerged, explain why and exit without proposing edits.
4. Prefer updating an existing Rule/Skill before creating a new one, and ask for user confirmation before writing.
</LEARN>`
		if arg != "" {
			prompt += "\nFocus: " + arg
		}
		return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
	case "/goal":
		if arg == "" {
			arg = "Complete the current goal thoroughly."
		}
		prompt := fmt.Sprintf(`<GOAL>
The user has marked this task with /goal, indicating that this task is intended to run thoroughly until verified completion without unnecessary pauses.
You should be extra thorough and only stop when you are confident the goal has been completely fulfilled. The system will continue execution until completion.
Once complete, include <!-- GOAL_COMPLETE --> in your response.
If the user explicitly asked to stop or cancel this goal, include <!-- GOAL_CANCELLED --> in your response.
</GOAL>
Goal: %s`, arg)
		return Expanded{Prompt: prompt, GoalActive: true, GoalTask: arg, MatchedCommand: cmdLower}, true
	}

	name := strings.TrimPrefix(cmdLower, "/")
	if name == "swarm" && arg != "" {
		sub, _, _ := strings.Cut(arg, " ")
		if !slices.Contains([]string{"status", "board", "list", "models", "title", "add", "kill", "cancel", "model", "fork"}, strings.ToLower(sub)) && !strings.HasPrefix(arg, "{") {
			if body, ok := BuiltinSkillBody("swarm"); ok {
				return Expanded{
					Prompt:         fmt.Sprintf("<SKILL>The user invoked /swarm (%s):\n%s</SKILL>\nTask: %s", name, body, arg),
					MatchedCommand: cmdLower,
				}, true
			}
		}
	}

	for _, w := range opts.Workflows {
		if strings.EqualFold(w.Name, name) {
			if w.Kind == "py" {
				prompt := fmt.Sprintf("<WORKFLOW>The user requested you run the %q workflow. Call the run_workflow tool with ScriptPath=%q.", w.Name, w.Path)
				if arg != "" {
					prompt += fmt.Sprintf(" Pass user arguments: %s.", arg)
				}
				prompt += "</WORKFLOW>"
				return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
			}
			raw, err := os.ReadFile(w.Path)
			if err != nil {
				return Expanded{}, false
			}
			prompt := fmt.Sprintf("<WORKFLOW name=%q path=%q>\n%s\n</WORKFLOW>", w.Name, w.Path, security.Redact(string(raw)))
			if arg != "" {
				prompt += "\nArguments: " + arg
			}
			return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
		}
	}

	for _, s := range opts.Skills {
		if strings.EqualFold(s.Name, name) {
			if body, ok := BuiltinSkillBody(s.Name); ok && strings.HasPrefix(s.Path, "builtin://") {
				prompt := fmt.Sprintf("<SKILL>The user mentioned the (%s) skill. Here are its contents:\n%s</SKILL>", s.Name, body)
				if arg != "" {
					prompt += "\nRequest: " + arg
				}
				return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
			}
			raw, err := os.ReadFile(s.Path)
			if err != nil {
				return Expanded{}, false
			}
			prompt := fmt.Sprintf("<SKILL>The user mentioned the (%s) skill. Here are its contents:\n%s</SKILL>", s.Name, security.Redact(string(raw)))
			if arg != "" {
				prompt += "\nRequest: " + arg
			}
			return Expanded{Prompt: prompt, MatchedCommand: cmdLower}, true
		}
	}
	return Expanded{}, false
}
