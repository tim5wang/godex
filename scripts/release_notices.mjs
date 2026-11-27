import { execFileSync } from "node:child_process";
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";

const output = process.argv[2];
if (!output) throw new Error("Usage: node scripts/release_notices.mjs <output-file>");

const go = (...args) => execFileSync("go", args, { encoding: "utf8" }).trim();
const licenseName = /^(licen[cs]e|copying|copyright|notice|patents|unlicense)([ ._-]|$)/i;

function noticeText(directory) {
  return readdirSync(directory, { withFileTypes: true })
    .filter((entry) => entry.isFile() && licenseName.test(entry.name))
    .map((entry) => entry.name)
    .sort()
    .map((name) => `--- ${name} ---\n${readFileSync(path.join(directory, name), "utf8").trim()}`)
    .join("\n\n");
}

const missing = [];
function section(name, text, identifier = "") {
  if (!text) missing.push(name);
  const label = identifier ? `${name} (${identifier})` : name;
  return `## ${label}\n\n${text || "License text unavailable in the resolved package."}`;
}

const goroot = go("env", "GOROOT");
const vendor = path.join(goroot, "src", "vendor");
const format = '{{if .Standard}}{{.Dir}}{{else}}{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}{{end}}';
const rows = [...new Set(go("list", "-mod=readonly", "-deps", "-f", format, "./cmd/godex")
  .split("\n")
  .filter(Boolean))].sort();
const modules = rows.filter((row) => row.includes("\t")).map((row) => row.split("\t"));
const goNotices = [section("Go runtime and standard library", noticeText(goroot))];
const stdVendorNotices = new Map();
for (const directory of rows.filter((row) => row.startsWith(vendor + path.sep))) {
  for (let current = directory; current !== vendor; current = path.dirname(current)) {
    if (stdVendorNotices.has(current)) break;
    const text = noticeText(current);
    if (text) {
      stdVendorNotices.set(current, text);
      break;
    }
  }
}
for (const [directory, text] of stdVendorNotices) {
  goNotices.push(section(`Go standard library vendor: ${path.relative(vendor, directory)}`, text));
}

function moduleNotice(name, version, directory) {
  const text = noticeText(directory);
  if (text) return text;
  if (
    name === "github.com/tim5wang/agent-local-voice-engine" &&
    version === "v0.0.0-20260909152619-71eb1897ab4e"
  ) {
    return readFileSync(
      new URL("release-licenses/agent-local-voice-engine.txt", import.meta.url),
      "utf8",
    ).trim();
  }
  if (name === "github.com/tim5wang/min-tui" && version === "v0.5.13") {
    return readFileSync(new URL("release-licenses/min-tui.txt", import.meta.url), "utf8").trim();
  }
  if (name !== "github.com/spf13/afero/sftpfs") return "";
  // This submodule's source headers name Apache-2.0, with the full
  // text at the root of the same tagged Afero source tree.
  const parent = modules.find(([module, release]) => module === "github.com/spf13/afero" && release === version);
  const header = readFileSync(path.join(directory, "sftp.go"), "utf8").split("\n\n")[0];
  if (!parent || !header.includes("Apache License, Version 2.0")) return "";
  return `${header}\n\n${noticeText(parent[2])}`;
}

for (const [name, version, directory] of modules) {
  goNotices.push(section(`${name}@${version}`, moduleNotice(name, version, directory)));
}

const frontend = JSON.parse(readFileSync("internal/uiassets/embedded_dist/.vite/licenses.json", "utf8"));
const webLicenseSources = {
  "@ant-design/icons-svg@4.4.2": ["ant-design-icons-svg.txt", "https://github.com/ant-design/ant-design-icons/blob/038764e4e46499212751a452704f64231fa756ba/LICENSE"],
  "bezier-js@6.1.4": ["bezier-js.txt", "https://github.com/Pomax/bezierjs/blob/a41f3e08e9724c9973eca0eb5c1304120e72fc70/README.md#license"],
  "format@0.2.2": ["format.txt", "https://github.com/samsonjs/format/blob/4f898096759776b7c84fa7a25b13c923dadfe46e/Readme.md#license"],
  "remark-math@6.0.0": ["remark-math.txt", "https://github.com/remarkjs/remark-math/blob/6.0.0/license"],
  "rehype-katex@7.0.1": ["remark-math.txt", "https://github.com/remarkjs/remark-math/blob/rehype-katex%407.0.1/license"],
  "is-mobile@5.0.0": ["is-mobile.txt", "https://github.com/juliangruber/is-mobile/blob/v5.0.0/README.md#license"],
  "victory-vendor@37.3.6": ["victory.txt", "https://github.com/FormidableLabs/victory/blob/v37.3.6/LICENSE.txt"],
};

function victoryVendorNotices(version) {
  const fromWeb = createRequire(new URL("../ui/web/package.json", import.meta.url));
  const fromRecharts = createRequire(fromWeb.resolve("recharts/package.json"));
  const manifest = fromRecharts.resolve("victory-vendor/package.json");
  if (JSON.parse(readFileSync(manifest, "utf8")).version !== version) return "";
  const vendorDir = path.join(path.dirname(manifest), "lib-vendor");
  return readdirSync(vendorDir, { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .map((entry) => entry.name)
    .sort()
    .map((name) => `--- Bundled ${name} ---\n${noticeText(path.join(vendorDir, name))}`)
    .join("\n\n");
}

function webNotice(name, version, text, identifier) {
  if (text) return text;
  const bundled = name.startsWith("@flowgram.ai/") && version === "1.0.15" && identifier === "MIT";
  const source = bundled
    ? ["flowgram.txt", "https://github.com/bytedance/flowgram.ai/blob/v1.0.15/LICENSE"]
    : webLicenseSources[`${name}@${version}`];
  if (!source) return "";
  const [file, url] = source;
  const upstream = readFileSync(new URL(`release-licenses/${file}`, import.meta.url), "utf8").trim();
  const vendorText = name === "victory-vendor" ? victoryVendorNotices(version) : "";
  return [`Source: ${url}`, upstream, vendorText].filter(Boolean).join("\n\n");
}

const webNotices = frontend.map(({ name, version, text, identifier }) =>
  section(`${name}@${version}`, webNotice(name, version, text, identifier), identifier),
);
const report = [
  "# GoDex third-party notices",
  "This index describes the Go modules linked for this platform and dependencies detected by the Vite bundle. GoDex's own MIT license is in LICENSE.",
  "# Go executable",
  ...goNotices,
  "# Embedded Web UI",
  ...webNotices,
];
writeFileSync(output, `${report.join("\n\n")}\n`);
if (missing.length) console.warn(`[release] ${missing.length} dependency entries lack full license text; see THIRD_PARTY_NOTICES.txt`);
