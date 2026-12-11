// family-hub-theme: the remembered theme on <html> before the page renders (load it first, as a same-origin file:
// the apps' Content-Security-Policy allows no inline scripts). Kept in step with index.js.
(function () {
  var themes = ['aurora', 'light', 'pastel'];
  var theme = 'aurora';
  try {
    var saved = localStorage.getItem('family-theme');
    if (themes.indexOf(saved) >= 0) theme = saved;
  } catch (e) {
    // Private mode or blocked storage
  }
  document.documentElement.setAttribute('data-theme', theme);
  // The phone's browser bar in the theme's colour from the first paint (--fh-theme-color in theme.css; a test keeps
  // them equal). The tag may come after this script: then once the page is parsed
  var colors = { aurora: '#0f172a', light: '#f4f5f7', pastel: '#fbf7f1' };
  var paint = function () {
    var meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.setAttribute('content', colors[theme]);
    return meta;
  };
  if (!paint()) document.addEventListener('DOMContentLoaded', paint);
})();
