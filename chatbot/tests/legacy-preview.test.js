// @vitest-environment node
import { expect, test } from "vitest";
import { gzipSync } from "node:zlib";
import { previewSource, readPreviewScript } from "../src/legacyPreview.js";

const loader = "new Function(await new Response(stream).text())()";
function compressed(text) {
  return new Blob([gzipSync(text)]).stream().pipeThrough(new DecompressionStream("gzip"));
}

test("ordinary documents pass through unchanged", async () => {
  const html = "<script>document.title='test'</script>";
  expect(await previewSource(html)).toBe(html);
});
test("rejects unrecognized and oversized wrappers without copying input", async () => {
  for (const data of ["AAAA", "A".repeat(810000)]) {
    const html = `<script>atob('${data}');${loader}</script>`;
    expect(await previewSource(html)).toMatch(/^<p role=alert>[^<>]+<\/p>$/);
  }
});
test("bounds decompressed bytes, rejects truncated gzip and malformed UTF-8", async () => {
  expect(await readPreviewScript(compressed("测试"))).toBe("测试");
  await expect(readPreviewScript(compressed("x".repeat((2 << 20) + 1)))).rejects.toThrow(/limit/);
  await expect(readPreviewScript(compressed(Buffer.from([255])))).rejects.toThrow();
  const stream = new Blob([gzipSync("test").subarray(0, 8)]).stream().pipeThrough(new DecompressionStream("gzip"));
  await expect(readPreviewScript(stream)).rejects.toThrow();
});
