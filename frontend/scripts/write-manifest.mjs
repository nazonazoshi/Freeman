// frontend/src と locales 配下の内容ハッシュを web/assets/build-manifest.json へ書き出す。
// Go 側のテスト（web/assets_build_test.go の TestChatJSUpToDate）が同じ計算をして比較するため、
// 走査対象・順序・ハッシュ化の方法はそちらと必ず一致させること。
// mtime ではなく内容を使うのは、git checkout で全ファイルの mtime が変わるため。
import { createHash } from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.dirname(fileURLToPath(import.meta.url));
const srcDir = path.resolve(root, "../src");
const localesDir = path.resolve(root, "../../locales");
const outFile = path.resolve(root, "../../web/assets/build-manifest.json");

// 相対パス（"/" 区切り）を再帰的に列挙する。
function listFiles(dir, base = dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...listFiles(full, base));
    } else if (entry.isFile()) {
      out.push(path.relative(base, full).split(path.sep).join("/"));
    }
  }
  return out;
}

// ルートごとに異なる接頭辞を付けて相対パスを一意にする。
function listEntries(dir, prefix) {
  return listFiles(dir).map((rel) => ({ rel: prefix + rel, full: path.join(dir, rel) }));
}

// Go の sort.Strings はバイト順なので、UTF-16 ではなく UTF-8 バイト列で比較する。
const entries = [
  ...listEntries(srcDir, "frontend/src/"),
  ...listEntries(localesDir, "locales/"),
].sort((a, b) => Buffer.compare(Buffer.from(a.rel), Buffer.from(b.rel)));

const hash = createHash("sha256");
for (const entry of entries) {
  hash.update(entry.rel);
  hash.update("\0");
  hash.update(fs.readFileSync(entry.full));
}

const manifest = { sourceHash: hash.digest("hex"), files: entries.length };
fs.writeFileSync(outFile, JSON.stringify(manifest, null, 2) + "\n");
console.log(`manifest: ${manifest.sourceHash} (${manifest.files} files) -> ${outFile}`);
