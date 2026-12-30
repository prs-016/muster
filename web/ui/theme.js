// Runs before anything is drawn, so the page never flashes the other theme.
(() => {
  const os = matchMedia('(prefers-color-scheme: dark)');
  window.theme = {
    get: () => localStorage.getItem('theme') || 'auto',
    set: t => { localStorage.setItem('theme', t); theme.show(); },
    show: () => {
      const t = theme.get(), dark = t === 'dark' || (t === 'auto' && os.matches);
      document.documentElement.dataset.theme = dark ? 'dark' : 'light';
      document.querySelector('meta[name=theme-color]').content = dark ? '#121413' : '#f4f5f3';
    },
  };
  os.addEventListener('change', theme.show);
  theme.show();
})();
