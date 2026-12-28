// One legacy, offline export. Never evaluate handlers or use the compressed
// payload as a generic script loader. The fingerprint covers markup AND code.
import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";

const fingerprint = "4f902fe196c88ba7e2da668b33a2402e6314fcb0f6c4d485ddb5f4375c5cebc8";
const maxExpanded = 2 << 20;
const unsupported = "<p role=alert>此压缩原型无法安全预览。请重新导出静态内联脚本版本，原文件仍可下载。</p>";

export async function readPreviewScript(stream) {
  const reader = stream.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true });
  let size = 0, text = "";
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) return text + decoder.decode();
      size += value.byteLength;
      if (size > maxExpanded) throw new Error("Prototype exceeds preview limit");
      text += decoder.decode(value, { stream: true });
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

// This replaces the export's string evaluator inside the opaque iframe.
// No property lookup by untrusted name, expressions or dynamic compilation.
const actions = String.raw`
const nav = /^go\('([a-zA-Z0-9_-]+)'\)$/.exec(code);
if(nav) return go(nav[1]);
const numbered = /^pg=(\d{1,4});render\(\)$/.exec(code);
if(numbered) { pg=Number(numbered[1]); return render(); }
const record = /^inspectRec\('([\w-]+)','([\w-]+)'\)$/.exec(code);
if(record) return inspectRec(record[1],record[2]);
const detail = /^directory04\.detail\('([\w-]+)','([\w-]+)','[^']*'\)$/.exec(code);
if(detail) return directory04.detail(detail[1],detail[2]);
const way = /^wayDetail\('([\w-]+)'\)$/.exec(code);
if(way) return wayDetail(way[1]);
switch(code) {
  case 'go(0);createOrder()': go(0);return createOrder();
  case 'go(0)': return go(0);
  case "go('routeAudit08');resetList();render()": go('routeAudit08');resetList();return render();
  case 'portal07.choose()': return portal07.choose();
  case 'pg--;render()': pg--;return render();
  case 'pg++;render()': pg++;return render();
  case 'jumpPage()': return jumpPage();
  case 'toggleMore(this)': return toggleMore(this);
  case 'this.form.requestSubmit()': return this.form.requestSubmit();
  case 'event.preventDefault();filter={...filter,...Object.fromEntries(new FormData(this))};pg=1;sel=[];render()':
    event.preventDefault();filter={...filter,...Object.fromEntries(new FormData(this))};pg=1;sel=[];return render();
  case "invoiceDesk('invoice')": return invoiceDesk('invoice');
  case "invoiceEntry('invoice')": return invoiceEntry('invoice');
  case "$('modal').close()": return $('modal').close();
  case 'switchRole(this.selectedIndex)': return switchRole(this.selectedIndex);
  case 'findPage(this.value)': return findPage(this.value);
  case 'resetList();render()': resetList(); return render();
  case "company=this.value;resetList();render()": company=this.value;resetList();return render();
  case "client=this.value;resetList();render()": client=this.value;resetList();return render();
  case "event.preventDefault()": return event.preventDefault();
  case "$('main').scrollTop=0": $('main').scrollTop=0;return;
}
event.preventDefault();
say('此操作不支持兼容预览，请使用静态内联脚本版本');
`;

export async function previewSource(source) {
  if (!source.includes("new Function(await new Response(stream).text())()")) return source;
  try {
    if (source.length > 800000) return unsupported;
    const html = source.trimEnd() + "\n";
    if (bytesToHex(sha256(new TextEncoder().encode(html))) !== fingerprint) return unsupported;
    const start = html.indexOf("<script>");
    const end = html.indexOf("</script>", start);
    const encoded = html.slice(start, end).match(/atob\('([A-Za-z0-9+/=]+)'\)/)?.[1];
    if (!encoded || encoded.length > 560000) return unsupported;
    const bytes = Uint8Array.from(atob(encoded), c => c.charCodeAt(0));
    const script = await readPreviewScript(new Blob([bytes]).stream().pipeThrough(new DecompressionStream("gzip")));
    if (/<\/script/i.test(script) || !script.includes("eval(code)")) return unsupported;
    return html.slice(0, start) + "<script>(function(){\n" +
      script.replace("eval(code)", () => actions) + "\n})();" + html.slice(end);
  } catch {
    return unsupported;
  }
}

export async function sendPreview(event, source) {
  const frame = event.currentTarget;
  const content = await previewSource(source);
  if (frame.isConnected) frame.contentWindow?.postMessage({ type: "agentflow-html-preview", source: content }, "*");
}
