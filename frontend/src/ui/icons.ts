// Go 埋め込みアイコン（web/assets/icons/*.svg）が原本。
// frontend/src/icons-raw/ は同期スクリプト（frontend/scripts/sync-icons.mjs）で
// web/assets/icons から生成される。手作業でコピーしないこと。
// ビルド時に文字列として取り込み、サーバー描画 <span class="icon"> と同じ構造で出す。
const modules = import.meta.glob<string>("../icons-raw/*.svg", { query: "?raw", import: "default", eager: true });

const byName = new Map<string, string>();
for (const [path, svg] of Object.entries(modules)) {
  const name = path.split("/").pop()?.replace(/\.svg$/, "") || "";
  if (name) byName.set(name, svg);
}

export function iconSVG(name: string): string {
  return byName.get(name) || "";
}
