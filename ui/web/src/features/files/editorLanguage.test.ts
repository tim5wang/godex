import { describe, expect, it } from "vitest";
import { detectLanguage, isPlainTextLanguage, loadLanguageSupport, type EditorLanguageId } from "./editorLanguage";
import { EditorState, type Extension } from "@codemirror/state";
import { ensureSyntaxTree, syntaxTree } from "@codemirror/language";
import { CompletionContext, type CompletionSource } from "@codemirror/autocomplete";
import { highlightTree, classHighlighter } from "@lezer/highlight";

describe("detectLanguage", () => {
  it("maps Go to the Go grammar", () => {
    // Regression: "go" was in the extension table but had no loader, so Go
    // files rendered as unhighlighted plain text.
    expect(detectLanguage("internal/agent/agent.go")).toBe("go");
  });

  it("maps YAML and YML to the YAML grammar", () => {
    expect(detectLanguage("godex.yaml")).toBe("yaml");
    expect(detectLanguage("config/app.yml")).toBe("yaml");
  });

  it("does not fall back to JavaScript for TypeScript", () => {
    // Regression: ts/tsx were both initialized as javascript(), which reparsed
    // generics as comparisons and left type annotations unstyled.
    expect(detectLanguage("src/lib/api.ts")).toBe("typescript");
    expect(detectLanguage("src/types.d.ts")).not.toBe("javascript");
  });

  it("distinguishes TSX from plain TypeScript", () => {
    // TSX needs both flags; treating it as TS makes JSX elements parse as errors.
    expect(detectLanguage("src/App.tsx")).toBe("tsx");
    expect(detectLanguage("App.tsx")).not.toBe(detectLanguage("api.ts"));
  });

  it("distinguishes JSX from plain JavaScript", () => {
    expect(detectLanguage("src/App.jsx")).toBe("jsx");
    expect(detectLanguage("src/util.js")).toBe("javascript");
  });

  it("keeps the already-supported languages", () => {
    expect(detectLanguage("a.json")).toBe("json");
    expect(detectLanguage("a.md")).toBe("markdown");
    expect(detectLanguage("a.css")).toBe("css");
    expect(detectLanguage("a.html")).toBe("html");
    expect(detectLanguage("a.py")).toBe("python");
    expect(detectLanguage("a.sql")).toBe("sql");
  });

  it("handles modern module extensions", () => {
    expect(detectLanguage("a.mjs")).toBe("javascript");
    expect(detectLanguage("a.cjs")).toBe("javascript");
    expect(detectLanguage("a.mts")).toBe("typescript");
    expect(detectLanguage("a.cts")).toBe("typescript");
  });

  it("degrades unknown formats to plain text", () => {
    expect(detectLanguage("binary.wasm")).toBe("text");
    expect(detectLanguage("data.unknownext")).toBe("text");
    expect(detectLanguage("LICENSE")).toBe("text");
    expect(isPlainTextLanguage(detectLanguage("data.unknownext"))).toBe(true);
  });

  it("does not treat a dotfile's name as an extension", () => {
    // ".gitignore" must not resolve to a "gitignore" extension, and a leading
    // dot is not an extension separator.
    expect(detectLanguage(".gitignore")).toBe("text");
    expect(detectLanguage("dir/.env")).toBe("shell");
  });

  it("recognizes extensionless and configuration file names before extensions", () => {
    expect(detectLanguage("go.mod")).toBe("gomod");
    expect(detectLanguage("src/go.work")).toBe("gomod");
    expect(detectLanguage("Makefile")).toBe("makefile");
    expect(detectLanguage("GNUmakefile")).toBe("makefile");
    expect(detectLanguage("Makefile.local")).toBe("makefile");
    expect(detectLanguage("build/rules.mk")).toBe("makefile");
    expect(detectLanguage(".env.local")).toBe("shell");
    expect(detectLanguage("config/.env.production")).toBe("shell");
    expect(detectLanguage("settings.ini")).toBe("properties");
    expect(detectLanguage("app.properties")).toBe("properties");
    expect(detectLanguage(".env.ts")).toBe("shell");
    expect(detectLanguage("C:\\settings\\.env")).toBe("shell");
  });

  it.each([
    ["go.mod", "module example.com/app\n\nrequire (\n example.com/lib v1.0.0 // indirect\n)\n"],
    [".env", '# settings\nexport PORT=8080\nNAME="test"\n'],
    ["Makefile", '# build\nall:\n\techo "$(TARGET)"\n'],
    ["config.ini", '# comment\n[server]\nport=8080\n'],
  ])("loads real token highlighting for %s", async (path, doc) => {
    const extension = await loadLanguageSupport(detectLanguage(path));
    expect(extension).not.toBeNull();
    const state = EditorState.create({ doc, extensions: extension! });
    ensureSyntaxTree(state, doc.length, 1000);
    const highlighted: string[] = [];
    highlightTree(syntaxTree(state), classHighlighter, (from, to) => highlighted.push(doc.slice(from, to)));
    expect(highlighted.length).toBeGreaterThan(0);
  });

  it("is case-insensitive about the extension", () => {
    expect(detectLanguage("A.GO")).toBe("go");
    expect(detectLanguage("B.Ts")).toBe("typescript");
  });

  it("uses the last segment of a dotted filename", () => {
    expect(detectLanguage("archive.test.ts")).toBe("typescript");
    expect(detectLanguage("a/b.c/deep/file.go")).toBe("go");
  });
});

// ---------------------------------------------------------------------------
// Completion wiring.
//
// These assert on the real `autocomplete` language data returned by
// `loadLanguageSupport` — the same extension `CodeEditor` hands to EditorState — never on
// package names. A source existing inside a package is not proof it is registered.
// ---------------------------------------------------------------------------

/** The `autocomplete` providers the loaded support exposes, in priority order. */
function completionProviders(extension: Extension, doc: string, pos = doc.length): readonly CompletionSource[] {
  const state = EditorState.create({ doc, extensions: extension });
  return state.languageDataAt<CompletionSource>("autocomplete", pos);
}

/** Label list per provider (index = priority), plus all labels flattened. */
async function completionOptions(
  extension: Extension,
  doc: string,
  pos = doc.length,
  explicit = false,
): Promise<{ perProvider: string[][]; all: string[] }> {
  const state = EditorState.create({ doc, extensions: extension });
  const context = new CompletionContext(state, pos, explicit);
  const perProvider: string[][] = [];
  for (const provider of state.languageDataAt<CompletionSource>("autocomplete", pos)) {
    const result = await provider(context);
    perProvider.push(result ? result.options.map((option) => option.label) : []);
  }
  return { perProvider, all: perProvider.flat() };
}

describe("completion sources actually registered by each loader", () => {
  it("lang-go already registers two sources and resolves local variables", async () => {
    // Evidence for the card's first checklist item: Go's completion data was ALREADY
    // picked up by `autocompletion()`. It was never the gap. The generic source this card
    // adds is the third provider, appended last.
    const doc = "package main\n\nfunc main() {\n\tvalue := 1\n\tva\n}\n";
    const pos = doc.indexOf("\tva\n") + 3;
    const extension = (await loadLanguageSupport("go"))!;

    // Two from go() itself (keyword/snippet + localCompletionSource) plus the fallback.
    expect(completionProviders(extension, doc, pos)).toHaveLength(3);

    const { perProvider } = await completionOptions(extension, doc, pos);
    expect(perProvider[0]).toEqual(expect.arrayContaining(["func", "var", "const"]));
    expect(perProvider[1]).toEqual(expect.arrayContaining(["value", "main"]));
    // The local source withholds every label the language already claims (`value`, `main`),
    // which is what keeps each candidate to a single row, and offers only what it must add.
    expect(perProvider[2]).not.toContain("value");
    expect(perProvider[2]).not.toContain("main");
    expect(perProvider[2]).toEqual(expect.arrayContaining(["va"]));
  });

  it("lang-javascript registers two sources for every TS/JS variant", async () => {
    const doc = "const myValue = 1;\nfunction f() {\n  myV\n}\n";
    const pos = doc.indexOf("myV\n") + 3;
    for (const language of ["typescript", "tsx", "javascript", "jsx"] as EditorLanguageId[]) {
      const extension = (await loadLanguageSupport(language))!;
      const { all } = await completionOptions(extension, doc, pos);
      // `myValue` comes from lang-javascript's own localCompletionSource, not the fallback.
      expect(all).toContain("myValue");
      expect(completionProviders(extension, doc, pos)).toHaveLength(3);
    }
  });

  it("lang-sql already offers dialect keywords through plain sql()", async () => {
    // The card assumed keywordCompletionSource was unregistered. It is registered by
    // `sql()` itself, so no config is needed and this test records the measurement.
    const extension = (await loadLanguageSupport("sql"))!;
    const { perProvider } = await completionOptions(extension, "sel");
    expect(perProvider[0]).toEqual(expect.arrayContaining(["select"]));
  });

  it("lang-json and lang-yaml register none of their own, so the local source carries them", async () => {
    // The gap this card closes: json() and yaml() expose zero autocomplete providers of
    // their own. Both now have exactly one — this card's local source, which is the only
    // thing they offer.
    const jsonDoc = '{"name": 1}\n  "na"';
    const jsonExtension = (await loadLanguageSupport("json"))!;
    expect(completionProviders(jsonExtension, jsonDoc)).toHaveLength(1);
    const json = await completionOptions(jsonExtension, jsonDoc, jsonDoc.length - 1);
    expect(json.perProvider[0]).toEqual(expect.arrayContaining(["name"]));

    const yamlDoc = "top:\n  name: a\n  nested:\n    deep: b\n  n";
    const yamlExtension = (await loadLanguageSupport("yaml"))!;
    expect(completionProviders(yamlExtension, yamlDoc)).toHaveLength(1);
    const yaml = await completionOptions(yamlExtension, yamlDoc);
    expect(yaml.all).toEqual(expect.arrayContaining(["name", "nested"]));
  });

  it("offers JSON keys as properties and YAML siblings before unrelated keys", async () => {
    const jsonDoc = '{"name": 1, "version": 2}\n  "n';
    const jsonState = EditorState.create({ doc: jsonDoc, extensions: (await loadLanguageSupport("json"))! });
    const [jsonSource] = jsonState.languageDataAt<CompletionSource>("autocomplete", jsonDoc.length);
    // Cursor after the typed `"n`, so the provider sees a real prefix to complete.
    const jsonResult = (await jsonSource(new CompletionContext(jsonState, jsonDoc.length, false)))!;
    expect(jsonResult.options.slice(0, 2).map((option) => option.label)).toEqual(["name", "version"]);
    expect(jsonResult.options.every((option) => option.type === "property")).toBe(true);

    const yamlDoc = "top:\n  name: a\n  nested:\n    deep: b\n  n";
    const yamlState = EditorState.create({ doc: yamlDoc, extensions: (await loadLanguageSupport("yaml"))! });
    const [yamlSource] = yamlState.languageDataAt<CompletionSource>("autocomplete", yamlDoc.length);
    const yamlResult = (await yamlSource(new CompletionContext(yamlState, yamlDoc.length, false)))!;
    // `n` sits at two spaces of indentation, like `name` and `nested` — not like `top`
    // (column 0) or `deep` (four spaces), which are therefore offered after them.
    expect(yamlResult.options.slice(0, 2).map((option) => option.label)).toEqual(["name", "nested"]);
  });

  it("does not inject the key source into code languages", async () => {
    // The `property` source is scoped to the formats that have no source of their own
    // (JSON/YAML) — a Go or TS file would otherwise get a `property` row for every
    // `something:` string it happens to contain.
    const doc = "package main\n\nvar table = map[string]string{\n\t\"key\": \"value\",\n}\n";
    const extension = (await loadLanguageSupport("go"))!;
    const state = EditorState.create({ doc, extensions: extension });
    const context = new CompletionContext(state, doc.length, true);
    for (const provider of state.languageDataAt<CompletionSource>("autocomplete", doc.length)) {
      const result = await provider(context);
      expect(result?.options.some((option) => option.type === "property")).toBe(false);
    }

    // The same document read as JSON DOES get them, which is the point of the switch.
    const jsonDoc = '{"key": "value"}';
    const jsonExtension = (await loadLanguageSupport("json"))!;
    const jsonState = EditorState.create({ doc: jsonDoc, extensions: jsonExtension });
    const [keyProvider] = jsonState.languageDataAt<CompletionSource>("autocomplete", jsonDoc.length);
    const keyResult = await keyProvider(new CompletionContext(jsonState, jsonDoc.length, true));
    expect(keyResult?.options.find((option) => option.label === "key")?.type).toBe("property");
  });

  it.each(["go", "typescript", "jsx", "json", "yaml", "python", "css", "html", "markdown", "sql", "text"] as EditorLanguageId[])(
    "appends the generic word source LAST for %s, so it cannot mask the language",
    async (language) => {
      const doc = "alphaValue alphabet\nal";
      const extension = (await loadLanguageSupport(language))!;
      const { perProvider } = await completionOptions(extension, doc);

      expect(perProvider.length).toBeGreaterThan(0);
      // Priority is positional: the fallback is the final provider.
      expect(perProvider[perProvider.length - 1]).toEqual(expect.arrayContaining(["alphaValue", "alphabet"]));
    },
  );

  it("gives plain text the generic source instead of nothing", async () => {
    // `text` used to resolve to null; a text file is exactly where buffer-derived
    // completion is the only thing available.
    const extension = await loadLanguageSupport("text");
    expect(extension).not.toBeNull();
    const { all } = await completionOptions(extension!, "alpha beta\nal");
    expect(all).toEqual(expect.arrayContaining(["alpha", "beta"]));
  });
});
