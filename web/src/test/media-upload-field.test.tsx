import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

import { MediaUploadField } from "@/components/common/MediaUploadField";

function fileOf(name: string, type: string, size = 16): File {
  const f = new File(["x"], name, { type });
  Object.defineProperty(f, "size", { value: size });
  return f;
}

function inputOf(container: HTMLElement): HTMLInputElement {
  return container.querySelector('input[type="file"]') as HTMLInputElement;
}

describe("MediaUploadField", () => {
  it("asset 令牌按应用 slug 解析成同源预览地址", () => {
    const { container } = render(
      <MediaUploadField
        label="首屏背景图"
        kind="image"
        slug="default"
        value="asset:01ABC"
        onChange={() => {}}
        onUpload={vi.fn()}
      />,
    );
    const img = container.querySelector(".media-thumb__el") as HTMLImageElement;
    expect(img).toBeTruthy();
    expect(img.getAttribute("src")).toBe("/api/apps/default/assets/01ABC");
  });

  it("上传成功后写回 asset 令牌并立即预览", async () => {
    const onChange = vi.fn();
    const onUpload = vi.fn(async () => ({ asset: "asset:N1", url: "/api/apps/default/assets/N1" }));
    const { container } = render(
      <MediaUploadField label="分享图" kind="image" slug="default" value="" onChange={onChange} onUpload={onUpload} />,
    );

    fireEvent.change(inputOf(container), {
      target: { files: [fileOf("a.png", "image/png")] },
    });

    await waitFor(() => expect(onChange).toHaveBeenCalledWith("asset:N1"));
    await waitFor(() => expect(container.querySelector(".media-thumb__el")).toBeTruthy());
  });

  it("类型不符与超限都在字段下方报错，且不发上传", async () => {
    const onUpload = vi.fn();
    const { container } = render(
      <MediaUploadField label="首屏视频" kind="video" value="" onChange={() => {}} onUpload={onUpload} />,
    );

    fireEvent.change(inputOf(container), {
      target: { files: [fileOf("a.png", "image/png")] },
    });
    expect(container.querySelector(".hint")?.textContent).toBe("请选择视频文件");

    fireEvent.change(inputOf(container), {
      target: { files: [fileOf("a.mp4", "video/mp4", 65 * 1024 * 1024)] },
    });
    expect(container.querySelector(".hint")?.textContent).toBe("文件超过 64MB 上限");
    expect(onUpload).not.toHaveBeenCalled();
  });

  it("移除清空值；外链先校验协议再写回", async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { container } = render(
      <MediaUploadField
        label="客服二维码"
        kind="image"
        value="https://cdn.example.com/a.png"
        onChange={onChange}
        onUpload={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: "移除" }));
    expect(onChange).toHaveBeenCalledWith("");

    await user.click(screen.getByRole("button", { name: "使用外链" }));
    const link = container.querySelector(".media-link input") as HTMLInputElement;
    fireEvent.change(link, { target: { value: "ftp://nope" } });
    await user.click(screen.getByRole("button", { name: "应用" }));
    expect(container.querySelector(".hint")?.textContent).toBe("外链必须以 http:// 或 https:// 开头");

    fireEvent.change(link, { target: { value: "https://cdn.example.com/b.png" } });
    await user.click(screen.getByRole("button", { name: "应用" }));
    expect(onChange).toHaveBeenLastCalledWith("https://cdn.example.com/b.png");
  });

  it("点击缩略图复用媒体预览弹窗（图片走大图层）", async () => {
    const user = userEvent.setup();
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <MediaUploadField
          label="首屏背景图"
          kind="image"
          value="https://cdn.example.com/a.png"
          onChange={() => {}}
          onUpload={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await user.click(container.querySelector(".media-thumb") as HTMLElement);
    expect(await screen.findByRole("dialog", { name: "媒体预览" })).toBeTruthy();
  });
});
