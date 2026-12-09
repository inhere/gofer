// Visitor page: reads the token out of the address once and removes it from the address bar.
(function () {
  'use strict';
  var fragment = location.hash.replace(/^#/, '');
  if (fragment) {
    history.replaceState(null, '', location.pathname + location.search);
  }
  document.getElementById('app').textContent = fragment ? 'Guest chat' : 'Open the invite link you were given.';
})();
