const MAX_CANVAS_SIDE = 16384;
const MAX_CANVAS_AREA = 110_000_000;

function parseSVGDimensions(svgText: string): { width: number; height: number } {
  const wMatch = svgText.match(/\bwidth="(\d+(?:\.\d+)?)"/);
  const hMatch = svgText.match(/\bheight="(\d+(?:\.\d+)?)"/);
  const w = wMatch ? Number(wMatch[1]) : 1200;
  const h = hMatch ? Number(hMatch[1]) : 800;
  return {
    width: Math.max(100, Math.ceil(Number.isFinite(w) ? w : 1200)),
    height: Math.max(100, Math.ceil(Number.isFinite(h) ? h : 800)),
  };
}

export interface RasterizePNGResult {
  blob: Blob;
  scaleUsed: number;
  downsampled: boolean;
  pixelWidth: number;
  pixelHeight: number;
}

/**
 * 将后端生成的纯静态离线 SVG（零 CSS 变量、零 foreignObject、内置跨平台离线字体栈）
 * 经离屏 Canvas 光栅化为 2x 高清 PNG，附带超大画布动态降采样护栏防止浏览器 Canvas 静默白图。
 */
export async function rasterizeSVGToPNG(
  svgText: string,
  desiredScale = 2,
  bgFill = '#0d1117',
): Promise<RasterizePNGResult> {
  const { width, height } = parseSVGDimensions(svgText);
  let scale = desiredScale;
  if (width * scale > MAX_CANVAS_SIDE) {
    scale = Math.min(scale, MAX_CANVAS_SIDE / width);
  }
  if (height * scale > MAX_CANVAS_SIDE) {
    scale = Math.min(scale, MAX_CANVAS_SIDE / height);
  }
  if (width * scale * height * scale > MAX_CANVAS_AREA) {
    scale = Math.min(scale, Math.sqrt(MAX_CANVAS_AREA / (width * height)));
  }
  scale = Math.max(0.5, Number(scale.toFixed(2)));
  const downsampled = scale < desiredScale - 0.05;

  const pixelWidth = Math.max(1, Math.round(width * scale));
  const pixelHeight = Math.max(1, Math.round(height * scale));

  const svgBlob = new Blob([svgText], { type: 'image/svg+xml;charset=utf-8' });
  const url = URL.createObjectURL(svgBlob);

  try {
    const img = await new Promise<HTMLImageElement>((resolve, reject) => {
      const el = new Image();
      el.onload = () => resolve(el);
      el.onerror = () => reject(new Error('浏览器解码 SVG 失败'));
      el.src = url;
    });

    const canvas = document.createElement('canvas');
    canvas.width = pixelWidth;
    canvas.height = pixelHeight;
    const ctx = canvas.getContext('2d');
    if (!ctx) {
      throw new Error('无法创建 2D Canvas 上下文');
    }
    ctx.fillStyle = bgFill;
    ctx.fillRect(0, 0, pixelWidth, pixelHeight);
    ctx.imageSmoothingEnabled = true;
    ctx.imageSmoothingQuality = 'high';
    ctx.drawImage(img, 0, 0, pixelWidth, pixelHeight);

    const pngBlob = await new Promise<Blob>((resolve, reject) => {
      canvas.toBlob(
        (b) => {
          if (b) resolve(b);
          else reject(new Error('导出 PNG Blob 失败（画布尺寸可能超出浏览器限制）'));
        },
        'image/png',
        1,
      );
    });

    return {
      blob: pngBlob,
      scaleUsed: scale,
      downsampled,
      pixelWidth,
      pixelHeight,
    };
  } finally {
    URL.revokeObjectURL(url);
  }
}

export function triggerBlobDownload(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/** 复制高清 PNG 到系统剪贴板；内网非 HTTPS 环境自动降级为下载 PNG 文件，保证 100% 可用 */
export async function copyPNGOrFallbackDownload(
  blob: Blob,
  fallbackFilename: string,
): Promise<'copied' | 'downloaded'> {
  const canClipboardImage =
    typeof window !== 'undefined' &&
    window.isSecureContext &&
    typeof navigator !== 'undefined' &&
    Boolean(navigator.clipboard?.write) &&
    typeof ClipboardItem !== 'undefined';

  if (canClipboardImage) {
    try {
      await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
      return 'copied';
    } catch {
      // 某些受限浏览器拒绝写入剪贴板时自动降级下载
    }
  }
  triggerBlobDownload(blob, fallbackFilename);
  return 'downloaded';
}
