// Light or dark. Alone, the page goes with the system. Opened inside New API's console (a chat
// link in its sidebar shows a page in a frame), it goes with the console, where a person can
// choose a theme apart from the system's. New API marks its choice as a class on <html>.
(() => {
  const system = matchMedia('(prefers-color-scheme: dark)');
  let host = null;
  try { if (parent !== window) host = parent.document.documentElement; } catch {} // framed by another origin
  const hosted = () => (host.classList.contains('dark') ? 'dark' : host.classList.contains('light') ? 'light' : '');
  const apply = () => { document.documentElement.dataset.theme = (host && hosted()) || (system.matches ? 'dark' : 'light'); };
  apply();
  system.addEventListener('change', apply);
  if (host) new MutationObserver(apply).observe(host, {attributes: true, attributeFilter: ['class']});
})();
