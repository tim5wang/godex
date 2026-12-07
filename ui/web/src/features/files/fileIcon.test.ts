import { describe, expect, it } from "vitest";
import {
  BgColorsOutlined,
  CodeOutlined,
  FileImageOutlined,
  FileMarkdownOutlined,
  FileOutlined,
  FileTextOutlined,
  FileZipOutlined,
  LockOutlined,
  SafetyCertificateOutlined,
  SettingOutlined,
  ToolOutlined,
} from "@ant-design/icons";
import { fileIcon, fileIconCategory } from "./fileIcon";

describe("fileIconCategory — by extension", () => {
  it("maps source code extensions to code", () => {
    for (const name of [
      "a.ts", "a.tsx", "a.mts", "a.cts", "a.js", "a.jsx", "a.mjs", "a.cjs",
      "a.py", "a.go", "a.rs", "a.java", "a.c", "a.h", "a.cpp", "a.cc", "a.hpp",
      "a.cs", "a.rb", "a.php", "a.swift", "a.kt", "a.scala", "a.sh", "a.zsh",
      "a.lua", "a.dart", "a.vue", "a.svelte", "a.sql", "a.proto", "a.graphql",
    ]) {
      expect(fileIconCategory(name), name).toBe("code");
    }
  });

  it("maps stylesheets to style", () => {
    for (const name of ["a.css", "a.scss", "a.sass", "a.less", "a.styl"]) {
      expect(fileIconCategory(name), name).toBe("style");
    }
  });

  it("maps data and config formats to data", () => {
    for (const name of [
      "a.json", "a.jsonc", "a.json5", "a.yaml", "a.yml", "a.toml", "a.ini",
      "a.cfg", "a.conf", "a.properties", "a.env", "a.xml", "a.csv",
    ]) {
      expect(fileIconCategory(name), name).toBe("data");
    }
  });

  it("maps prose to doc and markdown to markdown", () => {
    for (const name of ["a.txt", "a.text", "a.rst", "a.log"]) {
      expect(fileIconCategory(name), name).toBe("doc");
    }
    for (const name of ["a.md", "a.markdown", "a.mdx"]) {
      expect(fileIconCategory(name), name).toBe("markdown");
    }
  });

  it("maps pictures to image", () => {
    for (const name of [
      "a.png", "a.jpg", "a.jpeg", "a.gif", "a.svg", "a.webp", "a.ico",
      "a.bmp", "a.avif", "a.tiff",
    ]) {
      expect(fileIconCategory(name), name).toBe("image");
    }
  });

  it("maps archives to archive", () => {
    for (const name of ["a.zip", "a.tar", "a.gz", "a.tgz", "a.bz2", "a.xz", "a.rar", "a.7z", "a.zst"]) {
      expect(fileIconCategory(name), name).toBe("archive");
    }
  });

  it("falls back to generic for unknown extensions", () => {
    expect(fileIconCategory("a.unknownext")).toBe("generic");
    expect(fileIconCategory("data.bin")).toBe("generic");
  });
});

describe("fileIconCategory — extensionless special files", () => {
  it("recognises build files by name, not extension", () => {
    // Regression: these have no extension, so an extension-only lookup returned the
    // generic page icon and `Makefile` was indistinguishable from `LICENSE`.
    for (const name of [
      "Makefile", "makefile", "GNUmakefile", "Makefile.am",
      "Dockerfile", "Dockerfile.dev", "Containerfile", ".dockerignore",
      "go.mod", "go.sum", "go.work", "CMakeLists.txt",
    ]) {
      expect(fileIconCategory(name), name).toBe("build");
    }
  });

  it("recognises dotfiles and dot-env files", () => {
    for (const name of [".env", ".env.local", ".env.production", ".gitignore", ".gitattributes", ".editorconfig", ".prettierrc"]) {
      expect(fileIconCategory(name), name).toBe("data");
    }
  });

  it("recognises licence files", () => {
    for (const name of ["LICENSE", "LICENSE.md", "LICENSE.txt", "LICENCE", "COPYING", "NOTICE", "UNLICENSE"]) {
      expect(fileIconCategory(name), name).toBe("license");
    }
  });

  it("recognises named lockfiles", () => {
    for (const name of [
      "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "Cargo.lock",
      "poetry.lock", "composer.lock", "Gemfile.lock", "uv.lock",
    ]) {
      expect(fileIconCategory(name), name).toBe("lock");
    }
  });

  it("does not treat a bare '.lock' (a dotfile) as a lockfile", () => {
    // ".lock" is a dotfile with no extension; only "<name>.lock" is a lockfile.
    expect(fileIconCategory(".lock")).toBe("generic");
  });
});

describe("fileIconCategory — path handling", () => {
  it("ignores the directory part", () => {
    expect(fileIconCategory("ui/web/src/App.tsx")).toBe("code");
    expect(fileIconCategory("docs/notes/README.md")).toBe("markdown");
    expect(fileIconCategory("assets/logo.PNG")).toBe("image");
  });

  it("handles backslash separators (Windows-style paths)", () => {
    expect(fileIconCategory("ui\\web\\src\\api.ts")).toBe("code");
  });

  it("is case-insensitive", () => {
    // ".TS" must equal ".ts"; the tree shows real filenames, which are not lower-cased.
    expect(fileIconCategory("a.TS")).toBe(fileIconCategory("a.ts"));
    expect(fileIconCategory("App.TSX")).toBe("code");
    expect(fileIconCategory("README.MD")).toBe("markdown");
    expect(fileIconCategory("STYLE.CSS")).toBe("style");
    expect(fileIconCategory("MAKEFILE")).toBe("build");
    expect(fileIconCategory("license")).toBe("license");
  });

  it("classifies multi-level extensions by the last segment", () => {
    // Declaration files are code, not "d".
    expect(fileIconCategory("src/types.d.ts")).toBe("code");
    expect(fileIconCategory("backup.tar.gz")).toBe("archive");
    expect(fileIconCategory("app.min.js")).toBe("code");
  });

  it("does not read a leading dot as an extension", () => {
    // ".gitignore" is a dotfile: naive `split(".")` would produce "gitignore".
    expect(fileIconCategory(".gitignore")).toBe("data");
    expect(fileIconCategory(".npmignore")).toBe("data");
    // An unknown dotfile stays generic rather than becoming a bogus extension match.
    expect(fileIconCategory(".weirdfile")).toBe("generic");
  });

  it("survives empty or degenerate input", () => {
    expect(fileIconCategory("")).toBe("generic");
    expect(fileIconCategory(".")).toBe("generic");
    expect(fileIconCategory("a.")).toBe("generic");
  });
});

describe("fileIcon — shape (not just colour)", () => {
  // The acceptance criterion is that categories differ in glyph, not only tint.
  it("uses a different antd icon per category", () => {
    expect(fileIcon("a.ts").Icon).toBe(CodeOutlined);
    expect(fileIcon("a.css").Icon).toBe(BgColorsOutlined);
    expect(fileIcon("a.json").Icon).toBe(SettingOutlined);
    expect(fileIcon("a.txt").Icon).toBe(FileTextOutlined);
    expect(fileIcon("a.md").Icon).toBe(FileMarkdownOutlined);
    expect(fileIcon("a.png").Icon).toBe(FileImageOutlined);
    expect(fileIcon("a.zip").Icon).toBe(FileZipOutlined);
    expect(fileIcon("Makefile").Icon).toBe(ToolOutlined);
    expect(fileIcon("yarn.lock").Icon).toBe(LockOutlined);
    expect(fileIcon("LICENSE").Icon).toBe(SafetyCertificateOutlined);
    expect(fileIcon("a.unknownext").Icon).toBe(FileOutlined);
  });

  it("gives every category a distinct glyph", () => {
    const names = [
      "a.ts", "a.css", "a.json", "a.txt", "a.md", "a.png",
      "a.zip", "Makefile", "yarn.lock", "LICENSE", "a.unknownext",
    ];
    const glyphs = new Set(names.map((n) => fileIcon(n).Icon));
    expect(glyphs.size).toBe(names.length);
  });

  it("returns the colour class matching the category", () => {
    expect(fileIcon("a.ts").className).toBe("files-tree-icon files-tree-icon--code");
    expect(fileIcon("LICENSE").className).toBe("files-tree-icon files-tree-icon--license");
    expect(fileIcon("a.unknownext").className).toBe("files-tree-icon files-tree-icon--generic");
  });
});
