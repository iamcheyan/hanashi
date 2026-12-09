const systemTheme = window.matchMedia('(prefers-color-scheme: dark)');
let preferredTheme;
try {
  preferredTheme = localStorage.getItem('hoshi-theme') || localStorage.getItem('hanashi-theme');
} catch {}

function applyTheme() {
  const theme = preferredTheme || (systemTheme.matches ? 'dark' : 'light');
  document.documentElement.dataset.theme = theme;
  document.querySelector('meta[name="theme-color"]').content =
    theme === 'dark' ? '#161f25' : '#f7f4eb';
  document.querySelector('#theme')?.setAttribute('aria-pressed', String(theme === 'dark'));
}

applyTheme();
systemTheme.addEventListener('change', applyTheme);
document.addEventListener('DOMContentLoaded', () => {
  applyTheme();
  document.querySelector('#theme').addEventListener('click', () => {
    preferredTheme = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
    try {
      localStorage.setItem('hoshi-theme', preferredTheme);
    } catch {}
    applyTheme();
  });
});
