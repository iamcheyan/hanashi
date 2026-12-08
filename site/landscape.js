// Closely spaced contour lines give the hills their woodcut texture at any width.
const landscape = document.querySelector('.landscape');
function drawLandscape() {
  const ctx = landscape.getContext('2d');
  if (!ctx) return;
  const { width, height } = landscape.getBoundingClientRect();
  const scale = Math.min(window.devicePixelRatio || 1, 2);
  landscape.width = Math.round(width * scale);
  landscape.height = Math.round(height * scale);
  ctx.setTransform(scale, 0, 0, scale, 0, 0);
  const colors = getComputedStyle(landscape);
  const ink = colors.getPropertyValue('--ridge');
  const paper = colors.getPropertyValue('--sky');
  ctx.fillStyle = paper;
  ctx.fillRect(0, 0, width, height);
  ctx.fillStyle = colors.getPropertyValue('--sun');
  ctx.beginPath();
  ctx.arc(width * .84, height * .27, height * .142, 0, Math.PI * 2);
  ctx.fill();
  for (let hill = 0; hill < 3; hill++) {
    const profile = x => height * (.64 + hill * .13 + .15 * Math.sin(x / width * 5 + hill * 2.3) + .036 * Math.sin(x / width * 15 + hill));
    ctx.beginPath();
    ctx.moveTo(-1, height + 1);
    for (let x = -1; x < width + 3; x += 2) ctx.lineTo(x, profile(x));
    ctx.lineTo(width + 2, height + 1);
    ctx.closePath();
    ctx.fillStyle = paper;
    ctx.fill();
    ctx.save();
    ctx.clip();
    ctx.strokeStyle = ink;
    ctx.lineWidth = .8;
    ctx.globalAlpha = .42 + hill * .18;
    for (let depth = 0; depth < height; depth += 3.8) {
      ctx.beginPath();
      for (let x = 0; x <= width + 2; x += 2) {
        const y = profile(x + depth * .42) + depth + Math.sin(x * .043 + depth * .16) * .7;
        if (x === 0) ctx.moveTo(x, y);
        else ctx.lineTo(x, y);
      }
      ctx.stroke();
    }
    ctx.restore();
  }
}
new ResizeObserver(drawLandscape).observe(landscape);
new MutationObserver(drawLandscape).observe(document.documentElement, { attributes:true, attributeFilter:['data-theme'] });
