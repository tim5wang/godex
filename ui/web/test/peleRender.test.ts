import { describe, expect, it } from "vitest";
import { renderMermaidToSvg } from "../src/lib/peleRender";

/**
 * The Pele render path replaced mermaid.render() in DiagramBlock, and the old
 * path had no test at all: a broken diagram only showed up when a message
 * happened to contain one. renderMermaidToSvg is pure (no React, no DOM), so
 * the whole render pipeline is testable here.
 */
describe("renderMermaidToSvg", () => {
  it("renders a flowchart to an svg element", async () => {
    const { svg, type } = await renderMermaidToSvg("flowchart LR\n  A[开始] --> B[结束]", { idPrefix: "t1" });
    expect(type).toBe("flowchart");
    expect(svg.startsWith("<svg")).toBe(true);
    expect(svg).toContain('class="pele pele-flowchart"');
  });

  it("keeps CJK labels intact", async () => {
    const { svg } = await renderMermaidToSvg("flowchart TD\n  读取配置[读取配置文件] --> 校验{校验通过?}", {
      idPrefix: "t2",
    });
    expect(svg).toContain("读取配置文件");
    expect(svg).toContain("校验通过?");
  });

  it("applies classDef fills (status colouring survives the switch)", async () => {
    const source = [
      "flowchart LR",
      "  classDef gx-failed fill:#fff2f0,stroke:#ff4d4f,color:#cf1322",
      "  a[A] --> b[B]",
      "  class a gx-failed",
    ].join("\n");
    const { svg } = await renderMermaidToSvg(source, { idPrefix: "t3" });
    // Pele keeps the class name on the node group and inlines the fill, so both
    // the hook for CSS and the literal colour are present.
    expect(svg).toContain("gx-failed");
    expect(svg).toContain("#fff2f0");
  });

  it("gives each diagram its own node ids so two on one page do not collide", async () => {
    const a = await renderMermaidToSvg("flowchart LR\n  x --> y", { idPrefix: "dup-a" });
    const b = await renderMermaidToSvg("flowchart LR\n  x --> y", { idPrefix: "dup-b" });
    // Node identity is exposed as data-id and is diagram-local on purpose; what
    // must be unique per diagram are the internal SVG ids (markers, gradients).
    const idsOf = (svg: string) => [...svg.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]);
    const shared = idsOf(b.svg).filter((id) => idsOf(a.svg).includes(id));
    expect(shared).toEqual([]);
  });

  it("exposes nodes by data-id for click-to-select", async () => {
    const { svg } = await renderMermaidToSvg("flowchart LR\n  n_a[A] --> n_b[B]", { idPrefix: "t4" });
    // AgentGraphDiagram maps clicks back to backend node ids; Pele publishes the
    // source id on the node group, not in an id attribute like mermaid did.
    expect(svg).toContain('data-id="n_a"');
    expect(svg).toContain('data-id="n_b"');
  });

  it("rejects invalid source with a positioned error", async () => {
    await expect(renderMermaidToSvg("flowchart LR\n  A --> ]]]", { idPrefix: "t5" })).rejects.toMatchObject({
      code: "syntax",
    });
  });

  it("rejects diagram types it does not support (PlantUML stays on its own path)", async () => {
    await expect(renderMermaidToSvg("@startuml\nA -> B\n@enduml", { idPrefix: "t6" })).rejects.toMatchObject({
      code: "unsupported-diagram",
    });
  });
});
