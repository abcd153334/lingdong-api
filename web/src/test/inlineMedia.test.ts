import { describe, expect, it } from "vitest";

import { extractInlineMedia } from "@/lib/inlineMedia";

describe("extractInlineMedia", () => {
  it("提取 data[].b64_json", () => {
    const got = extractInlineMedia(
      `{"data":[{"b64_json":"aGVsbG8=","mime_type":"image/png"}]}`,
    );
    expect(got).toHaveLength(1);
    expect(got[0].mime).toBe("image/png");
    expect(got[0].dataUrl).toBe("data:image/png;base64,aGVsbG8=");
  });

  it("提取 output 里的 data URL", () => {
    const got = extractInlineMedia(`{"output":["data:image/webp;base64,AAAA"]}`);
    expect(got).toHaveLength(1);
    expect(got[0].mime).toBe("image/webp");
  });

  it("提取 result.images 里的内联音频", () => {
    const got = extractInlineMedia(
      `{"result":{"images":[{"url":"data:audio/mpeg;base64,AAAA"}]}}`,
    );
    expect(got).toHaveLength(1);
    expect(got[0].mime).toBe("audio/mpeg");
  });

  it("截断/非 JSON 返回空", () => {
    expect(extractInlineMedia(`{"data":[{"b64_json":"AAAA`)).toHaveLength(0);
    expect(extractInlineMedia("not json")).toHaveLength(0);
  });

  it("不把提示词里的 data: 误判成结果", () => {
    expect(
      extractInlineMedia(`{"prompt":"data:text/plain;base64,AAAA","model":"m"}`),
    ).toHaveLength(0);
  });
});
