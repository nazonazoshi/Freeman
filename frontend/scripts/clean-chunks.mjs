import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.dirname(fileURLToPath(import.meta.url));
const chunksDir = path.resolve(root, "../../web/assets/chunks");

// 古いハッシュ付き分割チャンクが go:embed に残り続けるのを防ぐため、ビルド前に掃除する。
fs.rmSync(chunksDir, { recursive: true, force: true });
