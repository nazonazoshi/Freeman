// web/assets/icons/*.svg（LICENSE を除く）を frontend/src/icons-raw/ へコピー同期する。
// 不要になったファイルは削除する。パスはスクリプト位置から解決する。
import { copyFileSync, existsSync, mkdirSync, readdirSync, rmSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.dirname(fileURLToPath(import.meta.url));
const srcDir = path.resolve(root, "../../web/assets/icons");
const destDir = path.resolve(root, "../src/icons-raw");

if (!existsSync(srcDir)) {
  console.error(`原本ディレクトリが見つかりません: ${srcDir}`);
  process.exit(1);
}

mkdirSync(destDir, { recursive: true });

const svgFiles = readdirSync(srcDir).filter((f) => f.endsWith(".svg")).sort();
const destFiles = new Set(readdirSync(destDir));

for (const file of svgFiles) {
  copyFileSync(path.join(srcDir, file), path.join(destDir, file));
  destFiles.delete(file);
}

for (const stale of destFiles) {
  rmSync(path.join(destDir, stale));
  console.log(`removed: ${stale}`);
}

console.log(`synced ${svgFiles.length} icons: ${srcDir} -> ${destDir}`);
