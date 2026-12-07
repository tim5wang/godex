import { describe, expect, it } from "vitest";
import { TableLoadError, decodeTableText, fetchCappedBytes } from "./tableLoad";

/** Build a Response whose body streams `chunks`, so the loader's streaming cap is
 *  exercised instead of a single in-memory buffer. */
function streamingResponse(chunks: Uint8Array[], init: { status?: number; contentLength?: number } = {}): Response {
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(chunk);
      controller.close();
    },
  });
  const headers = new Headers();
  if (init.contentLength != null) headers.set("content-length", String(init.contentLength));
  return new Response(stream, { status: init.status ?? 200, headers });
}

function fetchReturning(response: Response): typeof fetch {
  return (async () => response) as unknown as typeof fetch;
}

describe("fetchCappedBytes", () => {
  it("returns the body when it is under the cap", async () => {
    const bytes = await fetchCappedBytes("/u", {
      maxBytes: 8,
      fetchImpl: fetchReturning(streamingResponse([new Uint8Array([1, 2]), new Uint8Array([3])])),
    });
    expect(Array.from(bytes)).toEqual([1, 2, 3]);
  });

  it("rejects immediately when the declared length exceeds the cap", async () => {
    const error = await fetchCappedBytes("/u", {
      maxBytes: 4,
      fetchImpl: fetchReturning(streamingResponse([new Uint8Array([1])], { contentLength: 100 })),
    }).catch((e) => e);
    expect(error).toBeInstanceOf(TableLoadError);
    expect(error.code).toBe("too-large");
    expect(error.limit).toBe(4);
  });

  it("stops a chunked body that grows past the cap", async () => {
    // No content-length: the only defence is counting while streaming, which is the
    // case Go's chunked static handler actually produces.
    const error = await fetchCappedBytes("/u", {
      maxBytes: 4,
      fetchImpl: fetchReturning(streamingResponse([new Uint8Array([1, 2, 3]), new Uint8Array([4, 5])])),
    }).catch((e) => e);
    expect(error).toBeInstanceOf(TableLoadError);
    expect(error.code).toBe("too-large");
  });

  it("reports a non-2xx response with its status", async () => {
    const error = await fetchCappedBytes("/u", {
      maxBytes: 8,
      fetchImpl: fetchReturning(new Response("nope", { status: 404 })),
    }).catch((e) => e);
    expect(error).toBeInstanceOf(TableLoadError);
    expect(error.code).toBe("http-error");
    expect(error.status).toBe(404);
  });

  it("wraps a network failure instead of leaking the raw error", async () => {
    const error = await fetchCappedBytes("/u", {
      maxBytes: 8,
      fetchImpl: (async () => {
        throw new TypeError("Failed to fetch");
      }) as unknown as typeof fetch,
    }).catch((e) => e);
    expect(error).toBeInstanceOf(TableLoadError);
    expect(error.code).toBe("network");
  });

  it("falls back to arrayBuffer when the response has no stream", async () => {
    const bytes = await fetchCappedBytes("/u", {
      maxBytes: 8,
      fetchImpl: fetchReturning(new Response(new Uint8Array([7, 8]))),
    });
    expect(Array.from(bytes)).toEqual([7, 8]);
  });
});

describe("decodeTableText", () => {
  it("decodes UTF-8 including multi-byte characters", () => {
    const bytes = new TextEncoder().encode("名称,数量\n苹果,3");
    expect(decodeTableText(bytes)).toBe("名称,数量\n苹果,3");
  });

  it("replaces undecodable bytes instead of throwing", () => {
    // A GBK-encoded CSV should still show something; refusing the preview outright
    // would be worse than a few replacement characters.
    expect(() => decodeTableText(new Uint8Array([0xff, 0xfe, 0x41]))).not.toThrow();
  });

  it("strips a UTF-8 BOM", () => {
    expect(decodeTableText(new Uint8Array([0xef, 0xbb, 0xbf, 0x61]))).toBe("a");
  });
});
