import { iconSVG } from "../ui/icons";

const ICON_SIZE = 64;
const KNIFE_FRAMES = 12;
// base.css の .knife-spinner（1.1s で 1 回転）に合わせる。
const KNIFE_INTERVAL_MS = Math.round(1100 / KNIFE_FRAMES);

export interface FaviconController {
  /** 実行中セッション数の変化を反映する。 */
  update(activeCount: number): void;
  /** フォーカス・表示復帰時に完了バッジを消す。 */
  clearBadgeOnFocus(): void;
  /** タイマーと非同期コールバックを破棄する。 */
  destroy(): void;
}

function prefersReducedMotion(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches
  );
}

function isTabInactive(): boolean {
  return document.hidden || (typeof document.hasFocus === "function" && !document.hasFocus());
}

/**
 * トップページのファビコンを制御する。
 * - 実行中（activeCount > 0）: knife.svg を回転アニメーション表示する。
 * - 実行中から 0 件へ遷移したとき: タブが非表示または非フォーカスなら赤丸バッジ付き通常アイコンを表示する。
 * - フォーカス・表示が戻ったとき: 完了バッジを消して通常アイコンに戻す。
 */
export function createFaviconController(
  faviconLink: HTMLLinkElement | null = document.querySelector<HTMLLinkElement>('link[rel*="icon"]'),
): FaviconController {
  const defaultFavicon = faviconLink?.href ?? "";
  let completedFavicon: string | null = null;
  let completedLoading = false;
  let knifeFrames: string[] | null = null;
  let knifeLoading = false;

  let currentActiveCount = 0;
  let hasCompletedBadge = false;
  let frameIndex = 0;
  let timer: ReturnType<typeof setInterval> | null = null;
  let destroyed = false;

  function setFavicon(href: string) {
    if (!destroyed && faviconLink && href) faviconLink.href = href;
  }

  function stopAnimation() {
    if (timer !== null) {
      clearInterval(timer);
      timer = null;
    }
  }

  function showCurrentKnifeFrame() {
    if (!knifeFrames || knifeFrames.length === 0) return;
    setFavicon(knifeFrames[frameIndex % knifeFrames.length]);
  }

  function startAnimation() {
    if (!knifeFrames || knifeFrames.length === 0) {
      loadKnifeFrames();
      return;
    }
    if (prefersReducedMotion()) {
      stopAnimation();
      frameIndex = 0;
      showCurrentKnifeFrame();
      return;
    }
    if (timer !== null) return;
    showCurrentKnifeFrame();
    timer = setInterval(() => {
      if (!knifeFrames || currentActiveCount === 0 || destroyed) {
        stopAnimation();
        return;
      }
      frameIndex = (frameIndex + 1) % knifeFrames.length;
      showCurrentKnifeFrame();
    }, KNIFE_INTERVAL_MS);
  }

  function loadKnifeFrames() {
    if (knifeFrames || knifeLoading || destroyed) return;
    const svg = iconSVG("knife");
    if (!svg) return;
    knifeLoading = true;
    const img = new Image();
    img.onload = () => {
      knifeLoading = false;
      if (destroyed) return;
      try {
        const frames: string[] = [];
        for (let i = 0; i < KNIFE_FRAMES; i++) {
          const canvas = document.createElement("canvas");
          canvas.width = ICON_SIZE;
          canvas.height = ICON_SIZE;
          const ctx = canvas.getContext("2d");
          if (!ctx) return;
          ctx.translate(ICON_SIZE / 2, ICON_SIZE / 2);
          ctx.rotate((Math.PI * 2 * i) / KNIFE_FRAMES);
          ctx.drawImage(img, -ICON_SIZE / 2, -ICON_SIZE / 2, ICON_SIZE, ICON_SIZE);
          frames.push(canvas.toDataURL("image/png"));
        }
        knifeFrames = frames;
        if (currentActiveCount > 0) startAnimation();
      } catch {
        knifeFrames = null;
      }
    };
    img.onerror = () => {
      knifeLoading = false;
      knifeFrames = null;
    };
    img.src = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
  }

  function loadCompletedFavicon() {
    if (completedFavicon || completedLoading || !defaultFavicon || destroyed) return;
    completedLoading = true;
    const img = new Image();
    img.onload = () => {
      completedLoading = false;
      if (destroyed) return;
      try {
        const canvas = document.createElement("canvas");
        canvas.width = ICON_SIZE;
        canvas.height = ICON_SIZE;
        const ctx = canvas.getContext("2d");
        if (!ctx) return;
        ctx.drawImage(img, 0, 0, ICON_SIZE, ICON_SIZE);
        ctx.beginPath();
        ctx.arc(ICON_SIZE - ICON_SIZE * 0.22, ICON_SIZE * 0.22, ICON_SIZE * 0.2, 0, Math.PI * 2);
        ctx.fillStyle = "#e0245e";
        ctx.fill();
        ctx.lineWidth = ICON_SIZE * 0.06;
        ctx.strokeStyle = "#fff";
        ctx.stroke();
        completedFavicon = canvas.toDataURL("image/png");
        if (currentActiveCount === 0 && hasCompletedBadge) setFavicon(completedFavicon);
      } catch {
        completedFavicon = null;
      }
    };
    img.onerror = () => {
      completedLoading = false;
      completedFavicon = null;
    };
    img.src = defaultFavicon;
  }

  function showCompletedBadge() {
    hasCompletedBadge = true;
    if (completedFavicon) {
      setFavicon(completedFavicon);
    } else {
      loadCompletedFavicon();
    }
  }

  return {
    update(activeCount: number) {
      if (destroyed) return;
      const prevCount = currentActiveCount;
      currentActiveCount = activeCount;
      if (activeCount > 0) {
        hasCompletedBadge = false;
        startAnimation();
        return;
      }
      stopAnimation();
      if (prevCount > 0 && isTabInactive()) {
        showCompletedBadge();
      } else if (hasCompletedBadge) {
        if (completedFavicon) {
          setFavicon(completedFavicon);
        } else {
          loadCompletedFavicon();
        }
      } else {
        setFavicon(defaultFavicon);
      }
    },
    clearBadgeOnFocus() {
      if (destroyed || !hasCompletedBadge || isTabInactive()) return;
      hasCompletedBadge = false;
      if (currentActiveCount === 0) setFavicon(defaultFavicon);
    },
    destroy() {
      destroyed = true;
      stopAnimation();
    },
  };
}
