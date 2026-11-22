import { execFileSync } from "node:child_process";
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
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
  if (text || name !== "github.com/spf13/afero/sftpfs") return text;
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
const webNotices = frontend.map(({ name, version, text, identifier }) =>
  section(`${name}@${version}`, text, identifier),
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
