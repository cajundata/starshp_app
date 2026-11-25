# Persona Avatars Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the colored dot used for persona identity with a generated shape+color+eyes avatar (GrokBot-style), everywhere a persona is shown today — message bubbles, the `@mention` popup, and a new avatar-rail switcher that replaces the `personaSel` dropdown.

**Architecture:** One new optional persona frontmatter field (`avatar_shape`) parsed and validated in `internal/persona` exactly like the existing `color` field, flowing through the existing `Persona` struct/Wails binding with no new DB columns or API endpoints. One shared frontend SVG-rendering helper replaces the three independent `.persona-dot` / `.mention-dot` / `<option>` render sites.

**Tech Stack:** Go (`internal/persona`), vanilla TypeScript + Vite (`frontend/src`), Wails v2 generated bindings.

**Spec:** [`docs/superpowers/specs/2026-11-24-grokbot-avatars-cli-personas-design.md`](../specs/2026-11-24-grokbot-avatars-cli-personas-design.md) — Part 1 only ("Persona avatars"). Part 2 (CLI-agent personas) is covered by a separate plan.

## Global Constraints

- Five fixed shapes only: `circle`, `blob`, `square`, `triangle`, `hexagon` (spec Part 1 §Frontmatter).
- `avatar_shape` is optional; omitted → deterministic default from the persona ID, same scheme as `color` (spec Part 1 §Frontmatter).
- An unrecognized `avatar_shape` value is a hard validation error — the persona is disabled and reported in the startup banner by filename, same treatment as a bad `color` (spec Part 1 §Frontmatter).
- No animation: eyes and shape are static (spec Overview, "Out of scope").
- Avatars render as inline SVG, parameterized by fill color — no image upload/asset pipeline (spec Part 1 §Rendering).
- The avatar rail **replaces** `personaSel`; it is not added alongside it (spec Part 1 §Avatar rail).
- Typed `@` stays the only mention entry point; the rail is not used for mentions (spec Part 1 §Avatar rail).
- No new frontend test infra — this project has none (`package.json` has only `tsc`/`vite`); verification is `tsc --noEmit` plus the manual smoke checklist in `docs/SMOKE.md`.

## Review Focus

- A persona file with `avatar_shape` set to valid-looking-but-wrong casing (`Blob`, `BLOB`) must be rejected, not silently coerced — shape matching is case-sensitive like the fixed set, unlike `color`'s hex regex which has no casing concept.
- A persona with no `color` **and** no `avatar_shape` must still get both a deterministic color and a deterministic shape independently — `assignShape` salts its hash input (Task 1 Step 3) precisely so shape is not a deterministic function of color (5 evenly divides 10, so an unsalted shared hash would make `hash%5` fully determined by `hash%10`).
- The avatar rail must render correctly when `cachedPersonas` is empty (fresh install, `personas/` just seeded) — no broken markup, same empty-state the dropdown had.
- Reopening a conversation (replay path) must stamp the same avatar as the live path did — `applyAttribution` is called from both `chat:run_started` and replay; both must resolve `Shape` through the same `personaById` lookup, not a path that only one of them populates.
- A persona ID present in `mentionMatches` mid-typing but deleted from disk before the turn sends must still fail the existing hard-error mention path — the avatar-rendering change must not alter `insertMention`'s behavior, since the rail's click handler is new code sitting next to unrelated existing mention logic.

---

### Task 1: `avatar_shape` persona field — parsing, validation, deterministic default

**Files:**
- Create: `internal/persona/shape.go`
- Create: `internal/persona/shape_test.go`
- Modify: `internal/persona/persona.go` (`Persona` struct, `frontmatter` struct, `parseFile`)
- Modify: `internal/persona/persona_test.go` (`TestLoadRegistryValid`, `TestLoadRegistryRejections`)

**Interfaces:**
- Produces: `persona.ValidShape(s string) bool`, `persona.Persona.Shape string` (JSON tag `shape`) — consumed by Task 2 (bindings) and Task 3 (frontend renderer).

- [ ] **Step 1: Write the failing tests in `shape_test.go`**

```go
package persona

import "testing"

func TestAssignShapeIsDeterministicAndValid(t *testing.T) {
	for _, id := range []string{"scout", "skeptic", "editor", "assistant"} {
		a, b := assignShape(id), assignShape(id)
		if a != b {
			t.Errorf("assignShape(%q) not deterministic: %q vs %q", id, a, b)
		}
		if !ValidShape(a) {
			t.Errorf("assignShape(%q) = %q, not a valid shape", id, a)
		}
	}
}

func TestValidShapeRejectsUnknownAndWrongCase(t *testing.T) {
	for _, bad := range []string{"", "star", "Circle", "BLOB", "blob "} {
		if ValidShape(bad) {
			t.Errorf("ValidShape(%q) = true, want false", bad)
		}
	}
}

func TestValidShapeAcceptsFixedSet(t *testing.T) {
	for _, s := range []string{"circle", "blob", "square", "triangle", "hexagon"} {
		if !ValidShape(s) {
			t.Errorf("ValidShape(%q) = false, want true", s)
		}
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/persona/... -run Shape -v`
Expected: FAIL — `assignShape` / `ValidShape` undefined.

- [ ] **Step 3: Implement `shape.go`**

```go
package persona

import "hash/fnv"

// shapes is the fixed set of avatar silhouettes a persona may choose via
// avatar_shape. The frontend renders each as a small SVG with static eyes.
var shapes = []string{"circle", "blob", "square", "triangle", "hexagon"}

func ValidShape(s string) bool {
	for _, v := range shapes {
		if s == v {
			return true
		}
	}
	return false
}

// assignShape picks a stable shape for a persona ID — same determinism
// contract as assignColor (color.go): same ID, same shape, across restarts
// and machines. The hash input is salted ("shape:" prefix) so shape and
// color are independent: len(shapes) divides len(palette) evenly, so
// hashing the bare ID for both would make shape a deterministic function
// of color (hash%5 is fully determined by hash%10), defeating the point
// of having two separately configurable visual attributes.
func assignShape(id string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte("shape:" + id))
	return shapes[h.Sum32()%uint32(len(shapes))]
}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/persona/... -run Shape -v`
Expected: PASS

- [ ] **Step 5: Write the failing tests for registry wiring in `persona_test.go`**

Extend the existing `scout.md` fixture in `TestLoadRegistryValid` to include `avatar_shape: blob` in frontmatter, and after the existing `Color` assertion add:

```go
if p.Shape != "blob" {
	t.Errorf("Shape = %q, want blob", p.Shape)
}
```

Add a new test for the default-assignment path:

```go
func TestLoadRegistryDefaultsShapeWhenOmitted(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "nameless.md", "---\nname: X\nmodel: gpt-5\n---\nbody\n")
	r := LoadRegistry(dir, models, toolset)
	if len(r.Issues) != 0 {
		t.Fatalf("unexpected issues: %v", r.Issues)
	}
	if !ValidShape(r.Personas[0].Shape) {
		t.Errorf("Shape = %q, not a valid default shape", r.Personas[0].Shape)
	}
}
```

Add a rejection case to the `cases` table in `TestLoadRegistryRejections`:

```go
{"badshape.md", "---\nname: X\nmodel: gpt-5\navatar_shape: hexagram\n---\nbody\n", "invalid avatar shape"},
```

- [ ] **Step 6: Run tests to verify they fail**

Run: `go test ./internal/persona/... -v`
Expected: FAIL on the three new/modified assertions — `Shape` field does not exist / frontmatter ignores `avatar_shape`.

- [ ] **Step 7: Wire `avatar_shape` into `persona.go`**

In the `Persona` struct, add after `Color`:
```go
Shape string `json:"shape"`
```

In the `frontmatter` struct, add after `Color`:
```go
AvatarShape string `yaml:"avatar_shape"`
```

In `parseFile`, after the existing color-resolution block (the `color := strings.TrimSpace(fm.Color) ...` block) and before the `return Persona{...}`, add:
```go
shape := strings.TrimSpace(fm.AvatarShape)
if shape == "" {
	shape = assignShape(id)
} else if !ValidShape(shape) {
	return Persona{}, "invalid avatar shape"
}
```

Add `Shape: shape,` to the returned `Persona` literal.

- [ ] **Step 8: Run full package tests to verify they pass**

Run: `go test ./internal/persona/... -v`
Expected: PASS, all tests including the three new/modified ones.

- [ ] **Step 9: Commit**

```bash
git add internal/persona/shape.go internal/persona/shape_test.go internal/persona/persona.go internal/persona/persona_test.go
git commit -m "feat(persona): add avatar_shape frontmatter field"
```

---

### Task 2: Regenerate Wails bindings for the `Shape` field

**Files:**
- Modify: `frontend/wailsjs/go/models.ts` (generated — `persona.Persona` class)

**Interfaces:**
- Consumes: `persona.Persona.Shape` (Task 1).
- Produces: `persona.Persona.shape: string` in the generated TS class — consumed by Task 3.

- [ ] **Step 1: Regenerate bindings**

Run: `wails generate module` from the repo root (or `cd frontend && wails build` if `generate module` is unavailable in this Wails version — confirm with `wails generate module -h` first).

- [ ] **Step 2: Verify the generated diff**

Run: `git diff frontend/wailsjs/go/models.ts`
Expected: the `persona.Persona` class gains `shape: string;` after `color: string;`, and the constructor gains `this.shape = source["shape"];` after the `color` assignment. No other class in the file changes.

- [ ] **Step 3: Verify the Go build and test suite still pass**

Run: `go build ./... && go test ./...`
Expected: PASS (bindings are generated TS, not Go — this confirms Task 1 didn't regress anything it touches).

- [ ] **Step 4: Commit**

```bash
git add frontend/wailsjs/go/models.ts
git commit -m "chore: regenerate wails bindings for persona.Shape"
```

---

### Task 3: Shared avatar renderer, wired into bubbles and the mention popup

**Files:**
- Create: `frontend/src/avatar.ts`
- Modify: `frontend/src/main.ts` (`PersonaInfo` type, `applyAttribution`, `updateMentionPopup`)
- Modify: `frontend/src/style.css` (`.persona-dot`, `.mention-dot` rules → avatar sizing rules)

**Interfaces:**
- Consumes: `PersonaInfo.shape: string` (new field, Task 2's generated type backs this at the API-call boundary; `PersonaInfo` itself is main.ts's local narrowed type).
- Produces: `renderAvatar(shape: string, color: string, size: number): string` (returns an inline SVG markup string) — consumed by Task 4.

- [ ] **Step 1: Implement `renderAvatar` in `frontend/src/avatar.ts`**

```typescript
const SHAPE_PATHS: Record<string, string> = {
  circle: '<circle cx="12" cy="12" r="10"/>',
  blob: '<path d="M4 12c0-5 3-9 8-9s8 4 8 9-3 8-8 8-8-4-8-8z"/>',
  square: '<rect x="3" y="3" width="18" height="18" rx="4"/>',
  triangle: '<path d="M12 3 21 20 3 20z"/>',
  hexagon: '<path d="M12 2 20.5 7v10L12 22 3.5 17V7z"/>',
}

// renderAvatar returns a static inline-SVG avatar: a fixed shape filled with
// `color`, with two simple eye dots. Unknown shapes fall back to "circle" so
// a persona whose file somehow slipped past validation still renders
// something rather than breaking the bubble/rail layout.
export function renderAvatar(shape: string, color: string, size: number): string {
  const path = SHAPE_PATHS[shape] || SHAPE_PATHS.circle
  return `<svg width="${size}" height="${size}" viewBox="0 0 24 24" fill="${color}" xmlns="http://www.w3.org/2000/svg">` +
    path +
    `<circle cx="9" cy="12" r="1.3" fill="#16161a"/><circle cx="15" cy="12" r="1.3" fill="#16161a"/>` +
    `</svg>`
}
```

- [ ] **Step 2: Type-check**

Run: `cd frontend && npx tsc --noEmit`
Expected: PASS, no errors.

- [ ] **Step 3: Wire `renderAvatar` into `applyAttribution` in `main.ts`**

In `applyAttribution` (main.ts:226-252), replace the `dot` span (currently `<span class="persona-dot">`) with an element whose `innerHTML` is `renderAvatar(p?.shape || 'circle', p?.color || NEUTRAL_COLOR, 18)`, keeping the existing `name` span and `model-chip` logic unchanged. Add `import { renderAvatar } from './avatar'` at the top of `main.ts`. Update the local `PersonaInfo` type (main.ts:22) to add `shape: string`.

- [ ] **Step 4: Wire `renderAvatar` into `updateMentionPopup` in `main.ts`**

In `updateMentionPopup` (main.ts:886-899), replace the `<span class="mention-dot" style="background:${p.color}">` markup with `${renderAvatar(p.shape, p.color, 16)}`.

- [ ] **Step 5: Update `style.css`**

Remove the `.persona-dot` and `#mentionPopup .mention-dot` rules (now unused — the SVG carries its own sizing via its `width`/`height` attributes). Add:
```css
.msg-attrib svg, #mentionPopup .mention-item svg { flex: none; border-radius: 4px; }
```

- [ ] **Step 6: Type-check and build**

Run: `cd frontend && npx tsc --noEmit && npm run build`
Expected: PASS.

- [ ] **Step 7: Manual verification**

Run: `wails dev`. Open a conversation with at least two personas that have run before. Confirm: each assistant bubble shows a shape+color+eyes icon where the dot used to be; typing `@` shows the same icon style in the autocomplete rows; an unconfigured persona (no `avatar_shape` in its file) still shows a consistent icon across app restarts.

- [ ] **Step 8: Commit**

```bash
git add frontend/src/avatar.ts frontend/src/main.ts frontend/src/style.css
git commit -m "feat(ui): render shape+color avatars in bubbles and mention popup"
```

---

### Task 4: Avatar rail — replaces the persona dropdown

**Files:**
- Modify: `frontend/index.html` (replace `<select id="personaSel">` with `<div id="personaRail">`)
- Modify: `frontend/src/main.ts` (`loadMeta`, the `personaSel` references in `send()` and `openConversation()`, footer persona-name lookup)
- Modify: `frontend/src/style.css` (new `.persona-rail` rules)

**Interfaces:**
- Consumes: `renderAvatar` (Task 3), `cachedPersonas: PersonaInfo[]` (existing module-level state in `main.ts`).
- Produces: a module-level `let pinnedPersonaId: string` in `main.ts`, replacing reads of `personaSel.value`, so Task 5 and any future code read the rail's selection the same way the dropdown's `.value` was read today.

- [ ] **Step 1: Replace the dropdown markup in `index.html`**

Change `<select id="personaSel"></select>` to `<div id="personaRail" class="persona-rail"></div>`.

- [ ] **Step 2: Add rail state and rendering to `main.ts`**

Replace the `personaSel` constant (main.ts:58) with:
```typescript
const personaRail = $('personaRail') as HTMLDivElement
let pinnedPersonaId = ''
```

Replace `loadMeta`'s dropdown population (main.ts:509-515) with a rail renderer:
```typescript
function renderPersonaRail() {
  personaRail.innerHTML = cachedPersonas.map(p =>
    `<button type="button" class="avatar-btn${p.id === pinnedPersonaId ? ' active' : ''}" data-id="${p.id}" title="${p.name}">` +
    renderAvatar(p.shape, p.color, 28) +
    `</button>`
  ).join('')
}
```
`loadMeta` calls `renderPersonaRail()` instead of setting `personaSel.innerHTML`, and if `pinnedPersonaId` is empty or no longer present in `cachedPersonas`, defaults it to `cachedPersonas[0]?.id || ''` before rendering.

- [ ] **Step 3: Add the click handler**

```typescript
personaRail.addEventListener('click', (e) => {
  const btn = (e.target as HTMLElement).closest('.avatar-btn') as HTMLElement | null
  if (!btn?.dataset.id || streaming) return
  pinnedPersonaId = btn.dataset.id
  renderPersonaRail()
  if (activeConv) void App.SetConversationPersona(activeConv, pinnedPersonaId)
})
```

- [ ] **Step 4: Replace every remaining `personaSel` read/write**

- `send()` (main.ts:526): `const pid = personaSel.value` → `const pid = pinnedPersonaId`.
- `openConversation()` (main.ts:495-498): the block that sets `personaSel.value = c.pinnedPersona` becomes `if (cachedPersonas.some(p => p.id === c.pinnedPersona)) pinnedPersonaId = c.pinnedPersona; renderPersonaRail()`.
- `updateFooter()` (main.ts:49): `const persona = personaSel.selectedOptions[0]?.text || ''` → `const persona = cachedPersonas.find(p => p.id === pinnedPersonaId)?.name || ''`.

Grep for any other `personaSel` reference after these edits and resolve it the same way (read `pinnedPersonaId` / `cachedPersonas`, write `pinnedPersonaId` + `renderPersonaRail()`).

- [ ] **Step 5: Style the rail in `style.css`**

```css
.persona-rail { display: flex; gap: 6px; overflow-x: auto; align-items: center; }
.persona-rail .avatar-btn { flex: none; background: none; border: 2px solid transparent; border-radius: 6px;
  padding: 2px; cursor: pointer; line-height: 0; }
.persona-rail .avatar-btn.active { border-color: #4fb3ff; }
```

- [ ] **Step 6: Type-check and build**

Run: `cd frontend && npx tsc --noEmit && npm run build`
Expected: PASS. A lingering `personaSel` reference surfaces here as a `Cannot find name 'personaSel'` compile error.

- [ ] **Step 7: Manual verification**

Run: `wails dev`. Confirm: the rail shows one avatar per persona; clicking one pins it (active ring moves, `SetConversationPersona` fires — check devtools network/console or a brief log); reopening a conversation restores the previously-pinned persona's active state; the context footer still shows the right persona name; sending a message still uses the clicked persona. Confirm an empty roster (temporarily rename the personas dir) renders an empty rail without errors.

- [ ] **Step 8: Commit**

```bash
git add frontend/index.html frontend/src/main.ts frontend/src/style.css
git commit -m "feat(ui): avatar rail replaces the persona dropdown"
```

---

### Task 5: Example personas, smoke checklist, and final verification pass

**Files:**
- Modify: `personas.example/scout.md`, `personas.example/skeptic.md` (add `avatar_shape:`)
- Modify: `docs/SMOKE.md` (new section)

**Interfaces:**
- Consumes: everything above. No new interfaces produced — this task is documentation/fixtures plus end-to-end verification.

- [ ] **Step 1: Add `avatar_shape` to the starter personas**

Add a distinct `avatar_shape:` line (e.g. `blob` for Scout, `hexagon` for Skeptic) to `personas.example/*.md` frontmatter, so a fresh copy-the-examples setup demonstrates the field rather than relying only on the deterministic default.

- [ ] **Step 2: Add a smoke section to `docs/SMOKE.md`**

Append after the existing `## Spec B — image generation (Nano Banana 2)` section:
```markdown
## Persona avatars

77. [ ] Each persona in the avatar rail shows a distinct shape+color icon; an unconfigured persona (no `avatar_shape` in its file) still gets one, stable across restarts.
78. [ ] Message bubbles show the same avatar as the rail for the persona that answered, live and after reopening the conversation.
79. [ ] Typing `@` shows the same avatar style in the mention autocomplete rows.
80. [ ] A persona file with an invalid `avatar_shape` (e.g. `avatar_shape: hexagram`) is disabled and named in the startup banner, same as a bad `color` is today.
81. [ ] Clicking an avatar in the rail pins that persona to the conversation; the active state (ring) moves to the clicked avatar and persists across app restart.
```

- [ ] **Step 3: Run the full backend suite one more time**

Run: `go test ./...`
Expected: PASS, all packages.

- [ ] **Step 4: Run the new smoke items**

Follow `docs/SMOKE.md` items 77-81 against `wails dev` with the example personas copied into the app directory. Check each box as it passes.

- [ ] **Step 5: Commit**

```bash
git add personas.example/scout.md personas.example/skeptic.md docs/SMOKE.md
git commit -m "docs: avatar_shape in starter personas and smoke checklist"
```
