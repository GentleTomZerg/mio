# Research: Writing a README for a small open-source CLI tool (mio)

> Research snapshot: this was gathered before the README rewrite. References to
> the 328-line "current README" below describe the earlier draft.

## Summary

A README is a landing page, not a manual: it should say what the project is, why it matters, who it is for, how to get one successful first run, and where deeper material lives (GitHub, *About READMEs*; Google docguide, *READMEs*; Write the Docs, *How to write software documentation*). For a CLI with existing `docs/`, the Diátaxis split applies directly: the README should behave like a short tutorial + bounded explanation + link hub, while command tables, configuration precedence, state formats, exit codes and recovery rules belong in the reference/how-to docs that mio already has. The current `/Users/tom/Projects/mio/README.md` (328 lines) is largely a reference manual, which is why it misses the point.

## Findings

### 1. What a README's job is, and the sections good READMEs use

**Claim:** A README is the first thing a visitor sees and should answer: what the project does, why it is useful, how to get started, where to get help, and who maintains it — and it should point to fuller documentation rather than contain it.

**Sources:**
- [GitHub Docs, *About the repository README file*](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-readmes) — "About READMEs" and "Wikis" sections.
- [GitHub Open Source Guides, *Starting an Open Source Project — Writing a README*](https://opensource.guide/starting-a-project/#writing-a-readme) — four README questions; "READMEs do more than explain how to use your project. They also explain why your project matters, and what your users can do with it."
- [Google Style Guide docguide, *READMEs*](https://google.github.io/styleguide/docguide/READMEs.html) — "A README is a short summary of the contents of a directory"; the five items a README should "include or point to".
- [Write the Docs, *How to write software documentation*](https://www.writethedocs.org/guide/writing/beginners-guide-to-docs/) — "What to include in software documentation" and "README template" (description, features, installation, contribute, support, license).
- [Standard Readme spec](https://github.com/RichardLitt/standard-readme/blob/main/spec.md) — sections Short Description, Install, Usage, Contributing, License.
- [Command Line Interface Guidelines (clig.dev), *Documentation*](https://clig.dev/#documentation) — "documentation … is where people go to understand what your tool is for, what it isn't for, how it works and how to do everything they might need to do."

**Support:** direct evidence. **Confidence:** high.

**Consensus section set (researcher synthesis):** title + one-line description; problem/positioning; quickstart with install and a runnable example; short "how it works"/scope; documentation links; help/contributing; license. CLI-specific additions from primary sources: the README is an expected place for "help on the web" alongside in-CLI help ([12 Factor CLI Apps, #1](https://medium.com/@jdxcode/12-factor-cli-apps-dd3c227a0e46)), and examples are "by far the most common referenced bit of documentation users will find" (same source).

### 2. Communicating positioning and differentiation without becoming a spec

**Claim:** State the problem solved, who the tool is for, what it is and is not, and how it differs from obvious alternatives in one short, opinionated passage; put the detail behind a link.

**Sources:**
- Write the Docs, *Show what problem your code solves*: "clearly state what your project does and why" ([source](https://www.writethedocs.org/guide/writing/beginners-guide-to-docs/)).
- Open Source Guides: the README can state "the goals of the project" ([source](https://opensource.guide/starting-a-project/#writing-a-readme)).
- clig.dev: documentation explains "what your tool is for, what it isn't for" ([source](https://clig.dev/#documentation)).
- Diátaxis, *Explanation*: good explanation provides context, discusses "choices, alternatives, possibilities", "can and must consider alternatives", and must be "closely bounded" so it does not absorb instruction or reference ([source](https://www.diataxis.fr/explanation/)).
- Diátaxis, *Tutorials*: "Ignore options and alternatives" inside a tutorial ([source](https://www.diataxis.fr/tutorials/)).
- Google docguide, *Documentation Best Practices*: "Duplication is Evil … Link to it instead" ([source](https://google.github.io/styleguide/docguide/best_practices.html)).

**Support:** direct evidence for the principles; the phrasing of mio's contrast is researcher inference. **Confidence:** high for principles, medium for the proposed wording.

**Patterns that work in first-party READMEs (direct evidence):**
- One paragraph + a link for a whole alternative comparison: `cli/cli` has a short "Comparison with hub" and links to `docs/gh-vs-hub.md` ([README](https://github.com/cli/cli/blob/trunk/README.md)).
- Explicit scope, including what it will not do: `mkcert` states "mkcert does not automatically configure servers to use the certificates, though, that's up to you" ([README](https://github.com/FiloSottile/mkcert/blob/master/README.md)).
- A non-goal in the first paragraph: `fd` says it is "a simple, fast and user-friendly alternative to `find`" and "does not aim to support all of `find`'s powerful functionality" ([README](https://github.com/sharkdp/fd/blob/master/README.md)).
- Honest "why / why not": `ripgrep` has both "Why should I use ripgrep?" and "Why shouldn't I use ripgrep?" as short bullet lists linking to GUIDE/FAQ ([README](https://github.com/BurntSushi/ripgrep/blob/master/README.md)).
- "Replaces X, Y, Z" as a one-line highlight: `uv` — "A single tool to replace `pip`, `pip-tools`, `pipx`, `poetry`, `pyenv`, `twine`, `virtualenv`, and more" ([README](https://github.com/astral-sh/uv/blob/main/README.md)).

**Researcher recommendation (inference):** give mio a 4–6 line "Why mio / who it's for" block: the job (one provider, one owned mihomo process, verified health, DNS restoration, crash recovery), then 2–3 contrast bullets (GUI like Clash Verge / mihomo Party; plain mihomo; hand-written scripts) and one "it is not a dashboard, config generator or multi-provider multiplexer" line. Only assert differences the repo's own docs support; keep the detail in `docs/lifecycle.md`/`docs/SPEC.md` and link.

### 3. Minimal "hello world" first run vs deeper concepts (Diátaxis)

**Claim:** The first-run example should be written as a tutorial (one linear path, concrete, expected output, no choices, minimal explanation); options, edge cases and concepts belong in how-to, reference or explanation material, linked from the README.

**Sources:**
- Diátaxis, *Tutorials*: "Anti-pedagogical temptations: abstraction, generalisation, explanation, choices, information"; "Ruthlessly minimise explanation"; "Ignore options and alternatives"; "Deliver visible results early and often"; "Maintain a narrative of the expected … Show the user actual example output"; also prepare users for surprising actions ("The command will probably return several hundred lines of logs") ([source](https://www.diataxis.fr/tutorials/)).
- Diátaxis, *The difference between a tutorial and how-to guide*: "the single most common conflation made in software product documentation is that between the tutorial and the how-to guide"; "A tutorial's path follows a single line. It doesn't offer choices or alternatives"; "A how-to guide will typically fork and branch" ([source](https://www.diataxis.fr/tutorials-how-to/)).
- Diátaxis, *How-to guides*: assumes competence; "action and only action; no digression, explanation, teaching"; "Omit the unnecessary"; "Refer to the x reference guide for a full list of options" ([source](https://www.diataxis.fr/how-to-guides/)).
- Diátaxis, *Start here*: when tempted to explain inside a tutorial, give "the most minimal explanation … and then link to an in-depth article" ([source](https://www.diataxis.fr/start-here/)).
- clig.dev, *Help*: concise help should contain only a description, "one or two example invocations", flag descriptions unless numerous, and a pointer to `--help`; "Lead with examples"; "If you've got loads of examples, put them somewhere else"; complex cases get "a fully-fledged tutorial" ([source](https://clig.dev/#help)).
- Write the Docs: "Provide a small code example"; "Keep your install instructions to a couple of lines for the basic case. Link to a page with more information and any caveats" ([source](https://www.writethedocs.org/guide/writing/beginners-guide-to-docs/)).
- Google developer documentation style guide, *Voice and tone*: avoid "simply", "It's easy", "quickly" in procedures ([source](https://developers.google.com/style/tone)).

**Support:** direct evidence. **Confidence:** high.

**Researcher inference for mio:** the README quickstart should be one uninterrupted path — install → `mio init` → paste one minimal provider → `mio provider switch NAME` → `mio start` → `mio status` → `mio stop` — with sample output per step, a one-line warning that `start` may prompt for `sudo` because the seeded `base.yaml` enables TUN, and links to `docs/configuration.md` for the full provider/import syntax. Drop the two-provider YAML, the temporary-deployment walkthrough and the "if 401/403" branch from the quickstart; those are how-to/explanation material.

### 4. Why READMEs get too long, and concrete trimming heuristics

**Claim:** READMEs bloat when they mix documentation kinds and duplicate reference material; the primary remedy is deleting or relocating content and linking out.

**Sources:**
- GitHub, *About READMEs*, "Wikis": "A README should only contain information necessary for developers to get started using and contributing to your project. Longer documentation is best suited for wikis" ([source](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-readmes)).
- Google docguide, *Minimum Viable Documentation*: "A small set of fresh and accurate docs is better than a large assembly of 'documentation' … Cut out everything unnecessary, including out-of-date, incorrect, or redundant information" and "frequently trimmed, like a bonsai tree"; *Duplication is Evil*: "Link to it instead" ([source](https://google.github.io/styleguide/docguide/best_practices.html)).
- Google docguide, *READMEs*: "short summary"; "include or point to"; "Links to relevant documentation" ([source](https://google.github.io/styleguide/docguide/READMEs.html)).
- Write the Docs: "Give users the information they need, but not too much"; FAQs "accumulate disparate content", "become hard to sort and search", and "tempt you to add content as a quick fix in lieu of creating actual, thorough documentation" ([source](https://www.writethedocs.org/guide/writing/beginners-guide-to-docs/)).
- Diátaxis, *The map*: structuring docs "around features of a product … is rarely successful"; blurring content types causes structural problems and collapse ([source](https://diataxis.fr/map/)).
- Diátaxis, *Explanation*: explanation "tends to absorb other things"; keep it bounded ([source](https://www.diataxis.fr/explanation/)).
- clig.dev: put loads of examples elsewhere so help "isn't really long"; full detail is the job of documentation, not help ([source](https://clig.dev/#help)).
- Standard Readme spec: Short Description must be "less than 120 characters"; Table of Contents is "optional for READMEs shorter than 100 lines"; longer detail "should be given in subsequent sections" (quoting perlmodstyle: a reader should refresh their memory "without hitting 'page down'") ([source](https://github.com/RichardLitt/standard-readme/blob/main/spec.md)).

**Support:** direct evidence. **Confidence:** high.

**Diagnosis of the current README (direct observation of `/Users/tom/Projects/mio/README.md`):** 328 lines. It contains a 15-row command reference across four tables ("What the commands mean"), the state-directory tree, selection-vs-deployment semantics, a full `mio.yaml` example and path precedence ("Optional preferences"), exit codes/JSON rules ("Automation"), and privilege/TUN/health/ownership rules ("Scope and platform notes"). The README's own Documentation table says `docs/SPEC.md` is the "CLI contract, results and acceptance criteria", `docs/configuration.md` covers "Files, precedence, provider examples, import policy grammar and merge rules", and `docs/lifecycle.md` covers "Durable state, activation protocol, privileges, health, DNS and recovery rules" — so nearly all of the reference-heavy content already has a documented home. (Researcher interpretation: this is relocation, not information loss.)

**Trimming heuristics (researcher synthesis, grounded above):**
1. Delete from README and link out anything that answers "what are all the flags/subcommands?" → `docs/SPEC.md` and `mio --help`.
2. Move anything answering "how do I handle situation X?" (401/403 activation, rollback failure, TUN sudo, ownership errors) → `docs/lifecycle.md` / future how-to docs.
3. Keep at most one sentence per moving part; if a second sentence is needed, it belongs in `docs/`.
4. Cut internal formats (state.json, generations, locks) unless they are needed for the reader's trust model; then keep one sentence + link.
5. Replace multi-line "or" paths in the quickstart with one chosen default; alternative commands are options, and tutorials should ignore options.
6. Do not add a manual table of contents; GitHub generates an "Outline" from headings ([GitHub, *About READMEs*, "Auto-generated table of contents"](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-readmes)).
7. Avoid an FAQ/catch-all section (Write the Docs FAQ caveats); prefer a short "Scope" list plus links.
8. Prefer imperative, concrete sentences; no "simply/easy/quickly" (Google *Voice and tone*).
9. Test: a reader should be able to refresh their memory "without hitting 'page down'" (Standard Readme, quoting perlmodstyle).

### 5. Exemplar first-party READMEs worth imitating

1. **`cli/cli` (GitHub CLI)** — [README](https://github.com/cli/cli/blob/trunk/README.md). One-sentence positioning ("GitHub on the command line … next to where you are already working with `git`"); one screenshot; a Documentation pointer; installation links out to per-OS docs; "Comparison with hub" is a single paragraph that delegates detail to `docs/gh-vs-hub.md`. *Copy:* the short landing-page shape and delegated comparison. *Context caveat:* it is a large product that can push install detail into `docs/`.
2. **`mkcert`** — [README](https://github.com/FiloSottile/mkcert/blob/master/README.md). Opens with one sentence ("simple tool for making locally-trusted development certificates. It requires no configuration"), a real runnable transcript showing success, then the problem paragraph (real CAs are dangerous/impossible for `localhost`, self-signed causes trust errors, managing a CA is arcane), an explicit non-goal, a security warning, then install by OS and "Advanced topics". *Copy:* show the tool working before explaining internals; state the non-goal; closest analogue to mio because it also changes machine state (trust store ≈ mio's DNS/TUN ownership). Its README is ~150 lines and still readable.
3. **`ripgrep`** — [README](https://github.com/BurntSushi/ripgrep/blob/master/README.md). First paragraph states what it does and its key default behaviour; "Documentation quick links" acts as the hub; "Why should I use ripgrep?" and "Why shouldn't I use ripgrep?" are short bullets with links; benchmarks live on the author's blog. *Copy:* the why/why-not pattern and link hub. *Ignore:* its overall length — reference detail lives in `GUIDE.md`/`FAQ.md`, not the README top.
4. **`uv`** — [README](https://github.com/astral-sh/uv/blob/main/README.md). One-line description; "Highlights" as linked bullets; one install block; "Documentation" pointer; each feature is a short console transcript followed by "See the … guide"; short FAQ; license. *Copy:* every claim is paired with a copyable transcript, and each section ends with a link to the deeper guide. *Context caveat:* much larger product.
5. **`fd`** — [README](https://github.com/sharkdp/fd/blob/master/README.md). The first paragraph positions it against `find` and states its non-goal; "Features" is a scannable list; "Demo" shows it; "How to use" starts with the simplest search. *Copy:* the positioning paragraph. *Ignore:* the long install matrix and manual-style depth; `fd`, `hyperfine`, `just`, `zoxide` and `fzf` (all read) have grown READMEs that function as manuals — a symptom to avoid in a small tool with a `docs/` directory.

### 6. Recommended outline and length budget for mio's README

**Budget (researcher recommendation grounded in Standard Readme's <120-char description / <100-line ToC anchors, GitHub's "short" + wiki guidance, and Google's "short summary"):** target **110–160 lines**, roughly **650–900 words of prose**, with at most 3 code blocks (install, quickstart commands, one minimal provider YAML) plus one short expected-output block. Current: 328 lines. Target: cut to roughly half.

| # | Section | Job (Diátaxis kind) | Content | Budget |
|---|---------|---------------------|---------|--------|
| 1 | Title + one-line description | What/who | ≤120 chars, what mio does + platform; same text as repo/GitHub description (Standard Readme) | 2–4 lines |
| 2 | Why mio / who it's for | Explanation (bounded) | Problem: mihomo config and process lifecycle; one provider per runtime; owns + verifies + rolls back + restores DNS + recovers. 2–3 contrast bullets (GUI / plain mihomo / scripts); one "not a dashboard or config generator" line; link to `docs/lifecycle.md` | 8–12 lines |
| 3 | Quickstart | Tutorial (single path) | Prereq + build; `mio init`; one minimal `providers.yaml`; `provider switch`; `start` (note possible sudo prompt); `status` output; `stop`. Link to `docs/configuration.md` for full options | 40–55 lines incl. code |
| 4 | How it works | Explanation / mental model | 3 inputs → generation → validation → owned process → checks; immutable generations; rollback; DNS restore; crash intent. One small diagram; link `docs/lifecycle.md` | 10–15 lines |
| 5 | Scope / not goals | Scope statement | No daemon; no live reload; one provider per runtime; Linux system DNS untouched; macOS + Linux only. Link details | 4–6 lines |
| 6 | Documentation | Link hub | Existing table trimmed to one line per doc (GLOSSARY, SPEC, configuration, lifecycle, architecture, migration) | 8–10 lines |
| 7 | Development / help / license | Contribution | Build + test commands (5 lines); where to get help; license if added | 8–12 lines |

**What to cut, and where it already belongs (researcher inference from the README's own Documentation table):**
- "What the commands mean" four tables (15 commands) → `docs/SPEC.md` and `mio --help`; optionally keep a 5-line list of the commands used in the quickstart.
- "Optional preferences" `mio.yaml` block + precedence → `docs/configuration.md`.
- Selection vs deployment, temporary deployments, state-dir tree, launch identity, recovery protocol, exit codes/JSON → `docs/lifecycle.md`, `docs/SPEC.md`, `GLOSSARY.md`.
- Privileges/TUN/upstream-home/health rules → `docs/lifecycle.md`; keep one sudo sentence in the quickstart and one bullet in Scope.
- The two-provider YAML, 401/403 guidance, `config explain` edit workflow → `docs/configuration.md` / how-to docs.

**Illustrative opening (researcher suggestion, not verified copy):** "`mio` runs one mihomo runtime for one provider on macOS and Linux. It builds the runtime, owns the mihomo process, checks that traffic passes, restores the DNS it changed, and recovers interrupted operations." Followed immediately by the "Why mio / who it's for" block.

## Contradictions
- **Length:** GitHub says longer documentation belongs in wikis and Google calls a README a "short summary", yet widely used first-party READMEs (`fd`, `ripgrep`, `hyperfine`, `just`, `zoxide`, `fzf`) are long and act as manuals. For mio, the wiki model fits better because `docs/` already exists and already owns the reference material; the exemplars are worth copying for their openings, not their length.
- **Table of contents:** Standard Readme requires a ToC (optional under 100 lines) while GitHub auto-generates an Outline from headings. Under 100 lines both permit omission; do not hand-maintain one.
- **Tutorial vs getting started:** Diátaxis says a tutorial's "purpose is not to help the user get something done" but uses study/work as the dividing line; Write the Docs frames installation/usage as straightforward steps. Treat mio's Quickstart as tutorial-like for learning the shape of the tool, and leave task recipes (switch back, recover, rotate providers) to how-to docs.

## Missing evidence
- No primary source gives an official word-count or line limit for READMEs; the 110–160-line / 650–900-word budget is a researcher heuristic anchored only in Standard Readme's 120-character description and 100-line ToC rule plus GitHub/Google's "short" language.
- `source_check` passage retrieval failed for three decision-critical quotes (GitHub wikis guidance, Diátaxis tutorial guidance, Google Minimum Viable Documentation); status reported "missing-evidence" with no passages fetched. Validation was instead done by direct fetch of each primary page, and the exact quotes are reproduced above. This is a tooling limitation, not a source conflict.
- The repo root has no `LICENSE` file (read attempt returned ENOENT), although Write the Docs, Open Source Guides and Standard Readme all recommend stating a license. The README cannot link to a license file until one is added.
- `docs/SPEC.md` is headed "Approved design · pending implementation"; verify it is current before moving the CLI contract there or linking it as the command reference.
- The specific GUI (Clash Verge / mihomo Party) and plain-mihomo comparisons come from project context, not verified primary sources; the new README should assert only differences the repo's docs support.
- Did not audit other `docs/` contents (only headers of SPEC/configuration/lifecycle) for existing "why"/positioning copy that could be reused.

## Sources
- Kept: [GitHub Docs, *About the repository README file*](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-readmes) — README job, five questions, wiki/length guidance, auto-outline, relative links.
- Kept: [GitHub Open Source Guides, *Starting an Open Source Project*](https://opensource.guide/starting-a-project/#writing-a-readme) — README explains why the project matters and states goals.
- Kept: [Google Style Guide docguide, *READMEs*](https://google.github.io/styleguide/docguide/READMEs.html) and [*Documentation Best Practices*](https://google.github.io/styleguide/docguide/best_practices.html) — short summary, include-or-point-to, Minimum Viable Documentation, Duplication is Evil.
- Kept: [Write the Docs, *How to write software documentation*](https://www.writethedocs.org/guide/writing/beginners-guide-to-docs/) — audience split, problem statement, small example, short install + link, license, FAQ caveats.
- Kept: [Diátaxis](https://www.diataxis.fr/) — [start-here](https://www.diataxis.fr/start-here/), [map](https://diataxis.fr/map/), [tutorials](https://www.diataxis.fr/tutorials/), [tutorials vs how-to](https://www.diataxis.fr/tutorials-how-to/), [how-to guides](https://www.diataxis.fr/how-to-guides/), [explanation](https://www.diataxis.fr/explanation/).
- Kept: [clig.dev](https://clig.dev/) — Documentation vs help, concise help contents, lead with examples, move examples elsewhere. KEPT for CLI-specific principles.
- Kept: [12 Factor CLI Apps (Jeff Dickey)](https://medium.com/@jdxcode/12-factor-cli-apps-dd3c227a0e46) — README as web help, examples most referenced, README overview + local dev/test instructions.
- Kept: [Google developer documentation style guide, *Voice and tone*](https://developers.google.com/style/tone) — avoid "simply/easy/quickly", buzzwords, exclamation marks; reader is in a hurry.
- Kept: [Standard Readme spec](https://github.com/RichardLitt/standard-readme/blob/main/spec.md) — <120-char description, <100-line ToC threshold, required Install/Usage code blocks, progressive detail.
- Kept (exemplars): [cli/cli](https://github.com/cli/cli/blob/trunk/README.md), [mkcert](https://github.com/FiloSottile/mkcert/blob/master/README.md), [ripgrep](https://github.com/BurntSushi/ripgrep/blob/master/README.md), [uv](https://github.com/astral-sh/uv/blob/main/README.md), [fd](https://github.com/sharkdp/fd/blob/master/README.md).
- Read but deprioritized as exemplars: [hyperfine](https://github.com/sharkdp/hyperfine/blob/master/README.md), [just](https://github.com/casey/just/blob/master/README.md), [zoxide](https://github.com/ajeetdsouza/zoxide/blob/main/README.md), [fzf](https://github.com/junegunn/fzf/blob/master/README.md) — long, manual-style READMEs; cited only as cautionary examples.
- Rejected: search-result SEO/listicle pages (e.g., workshop handouts, "Make a README", blog comparisons of README length); GitHub Copilot "Create README" prompt docs (generated guidance, not normative); third-party summaries of Diátaxis.

## Next steps
1. Confirm `docs/SPEC.md` is current and decide whether the README keeps a 5-command quickstart list or no command list at all.
2. Add a `LICENSE` (or state plainly that none exists yet) before citing license guidance in the README.
3. Draft the README to the outline above, then run the quickstart on a clean macOS and Linux machine (Diátaxis "perfect reliability") and check whether a new reader can explain mio's job after the first screen.
4. Optionally skim `GLOSSARY.md` and `docs/migration.md` for existing "why" copy to reuse in the positioning block.
