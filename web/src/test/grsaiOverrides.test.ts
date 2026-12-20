import { describe, expect, it } from "vitest";

import { GRSAI_PROTOCOLS } from "@/lib/adapterOptions.gen";
import {
  mergeGrsaiAdapterOptions,
  parseGrsaiOverrides,
  stringifyGrsaiOverrides,
} from "@/lib/grsaiOverrides";

describe("grsaiOverrides", () => {
  it("空文本解析为空对象", () => {
    expect(parseGrsaiOverrides("   ")).toEqual({ value: {} });
  });

  it("合法覆盖表解析成功并保留 protocol / upstream_model", () => {
    const got = parseGrsaiOverrides(
      '{"happywan":{"protocol":"video.wan"},"my-model":{"protocol":"image.nano-banana","upstream_model":"x"}}',
    );
    expect(got.error).toBeUndefined();
    expect(got.value).toEqual({
      happywan: { protocol: "video.wan" },
      "my-model": { protocol: "image.nano-banana", upstream_model: "x" },
    });
  });

  it("拒绝非法 JSON / 非对象 / 未知子键 / 非法协议 / 非字符串值", () => {
    expect(parseGrsaiOverrides("{").error).toContain("JSON");
    expect(parseGrsaiOverrides("[]").error).toContain("JSON 对象");
    expect(parseGrsaiOverrides('{"m":{"mode":"std"}}').error).toContain("未知字段");
    expect(parseGrsaiOverrides('{"m":{"protocol":"video.kling"}}').error).toContain("不支持");
    expect(parseGrsaiOverrides('{"m":{"protocol":123}}').error).toContain("字符串");
    expect(parseGrsaiOverrides('{"":{"protocol":"video.wan"}}').error).toContain("不能为空");
  });

  it("所有生成协议都可作为覆盖协议", () => {
    for (const p of GRSAI_PROTOCOLS) {
      expect(parseGrsaiOverrides(`{"m":{"protocol":"${p}"}}`).error).toBeUndefined();
    }
  });

  it("stringify 只渲染对象，空对象返回空串", () => {
    expect(stringifyGrsaiOverrides(undefined)).toBe("");
    expect(stringifyGrsaiOverrides({})).toBe("");
    expect(stringifyGrsaiOverrides({ m: { protocol: "video.wan" } })).toContain('"protocol"');
  });

  it("merge 只替换 model_overrides，保留其余既有配置", () => {
    const existing = {
      auth_prefix: "-",
      paths: { submit: "/x" },
      resolution_map: { "video.wan": { "720p": "720p" } },
      model_overrides: { old: { protocol: "image" } },
    };
    const merged = mergeGrsaiAdapterOptions(existing, { happywan: { protocol: "video.wan" } });
    expect(merged).toEqual({
      auth_prefix: "-",
      paths: { submit: "/x" },
      resolution_map: { "video.wan": { "720p": "720p" } },
      model_overrides: { happywan: { protocol: "video.wan" } },
    });
  });

  it("清空 override：保留其它键；仅剩空对象时显式返回 {}", () => {
    expect(mergeGrsaiAdapterOptions({ paths: { submit: "/x" }, model_overrides: { m: { protocol: "image" } } }, {})).toEqual({
      paths: { submit: "/x" },
    });
    expect(mergeGrsaiAdapterOptions({ model_overrides: { m: { protocol: "image" } } }, {})).toEqual({});
    expect(mergeGrsaiAdapterOptions(undefined, {})).toBeNull();
  });
});
