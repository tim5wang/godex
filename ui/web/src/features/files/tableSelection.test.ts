import { describe, expect, it } from "vitest";
import {
  cellInRange,
  clampRange,
  columnBandRange,
  normalizeRange,
  parseCellCoords,
  rangeSize,
  rangesEqual,
  wholeTableRange,
} from "./tableSelection";

// The selection is modelled as DATA, not as a DOM Range: with `scroll.y` antd renders the
// header and the body as two separate containers, so a drag across them cannot produce a
// single browser selection. These tests therefore pin the coordinate arithmetic — the part
// the DOM cannot be trusted to do.

describe("normalizeRange", () => {
  it("orders a down-right drag", () => {
    expect(normalizeRange({ row: 1, col: 2 }, { row: 4, col: 5 })).toEqual({ r0: 1, r1: 4, c0: 2, c1: 5 });
  });

  it("orders an up-left drag identically", () => {
    expect(normalizeRange({ row: 4, col: 5 }, { row: 1, col: 2 })).toEqual({ r0: 1, r1: 4, c0: 2, c1: 5 });
  });

  it("treats a single cell as a 1×1 rectangle", () => {
    expect(normalizeRange({ row: 3, col: 1 }, { row: 3, col: 1 })).toEqual({ r0: 3, r1: 3, c0: 1, c1: 1 });
  });

  it("spans the header row when the drag starts there", () => {
    // Row 0 is the header: a drag from a header cell down into the body must include it.
    expect(normalizeRange({ row: 0, col: 0 }, { row: 2, col: 1 })).toEqual({ r0: 0, r1: 2, c0: 0, c1: 1 });
  });
});

describe("clampRange", () => {
  it("cuts a range that runs past the shrunken table", () => {
    expect(clampRange({ r0: 0, r1: 99, c0: 0, c1: 9 }, 3, 2)).toEqual({ r0: 0, r1: 2, c0: 0, c1: 1 });
  });

  it("returns null for an empty table", () => {
    expect(clampRange({ r0: 0, r1: 1, c0: 0, c1: 1 }, 0, 0)).toBeNull();
  });

  it("returns null when the range starts entirely past the table", () => {
    expect(clampRange({ r0: 5, r1: 6, c0: 0, c1: 1 }, 3, 2)).toBeNull();
  });
});

describe("cellInRange", () => {
  const range = { r0: 1, r1: 3, c0: 2, c1: 4 };

  it("includes the corners", () => {
    expect(cellInRange(range, 1, 2)).toBe(true);
    expect(cellInRange(range, 3, 4)).toBe(true);
  });

  it("excludes cells just outside any edge", () => {
    expect(cellInRange(range, 0, 2)).toBe(false);
    expect(cellInRange(range, 4, 2)).toBe(false);
    expect(cellInRange(range, 1, 1)).toBe(false);
    expect(cellInRange(range, 1, 5)).toBe(false);
  });
});

describe("rangesEqual / rangeSize", () => {
  it("compares by value", () => {
    expect(rangesEqual({ r0: 0, r1: 1, c0: 2, c1: 3 }, { r0: 0, r1: 1, c0: 2, c1: 3 })).toBe(true);
    expect(rangesEqual({ r0: 0, r1: 1, c0: 2, c1: 3 }, { r0: 0, r1: 1, c0: 2, c1: 4 })).toBe(false);
  });

  it("reports dimensions for the copy confirmation", () => {
    expect(rangeSize({ r0: 2, r1: 4, c0: 1, c1: 1 })).toEqual({ rows: 3, cols: 1 });
  });
});

describe("wholeTableRange / columnBandRange", () => {
  it("covers every rendered cell, header included", () => {
    expect(wholeTableRange(4, 3)).toEqual({ r0: 0, r1: 3, c0: 0, c1: 2 });
  });

  it("has nothing to select in an empty table", () => {
    expect(wholeTableRange(0, 3)).toBeNull();
    expect(columnBandRange(0, 0, 0)).toBeNull();
  });

  it("selects a header click's whole column, header row first", () => {
    expect(columnBandRange(2, 2, 5)).toEqual({ r0: 0, r1: 4, c0: 2, c1: 2 });
  });

  it("orders a shift-clicked column band", () => {
    expect(columnBandRange(4, 1, 3)).toEqual({ r0: 0, r1: 2, c0: 1, c1: 4 });
  });
});

describe("parseCellCoords", () => {
  it("reads the dataset coordinates", () => {
    expect(parseCellCoords("3", "7")).toEqual({ row: 3, col: 7 });
  });

  it("accepts the header row, which is row 0", () => {
    expect(parseCellCoords("0", "0")).toEqual({ row: 0, col: 0 });
  });

  it("rejects missing, empty, negative and non-numeric values", () => {
    expect(parseCellCoords(null, "1")).toBeNull();
    expect(parseCellCoords("1", undefined)).toBeNull();
    expect(parseCellCoords("", "1")).toBeNull();
    expect(parseCellCoords("-1", "1")).toBeNull();
    expect(parseCellCoords("1.5", "1")).toBeNull();
    expect(parseCellCoords("abc", "1")).toBeNull();
  });
});
