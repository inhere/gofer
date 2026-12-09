// Visitor page of a gofer guest group. It talks to the /g/<group>/* routes of the server it was
// loaded from, with the member token in the Authorization header.
//
// Token handling (design: token and transport):
//  - the address fragment is read once and wiped from the address bar at once (replaceState), so
//    neither the invite token nor a view ticket stays in the URL, the history or a screenshot;
//  - an invite token (gi_) only shows the join form, nothing joins by itself;
//  - a view ticket (gv_) is traded for a session token, once;
//  - the member token lives in sessionStorage under this page's own key and nowhere else;
//  - everything the page shows is set with textContent, never parsed as markup.
(function () {
  'use strict';

  var m = location.pathname.match(/^(.*)\/g\/([^\/]+)\/?$/);
  if (!m) {
    return;
  }
  var api = m[1] + '/g/' + m[2];
  var storeKey = 'guest-chat-member:' + m[2];
  var app = document.getElementById('app');

  // Read the fragment and wipe it before anything else can fail.
  var fragment = location.hash.replace(/^#/, '');
  history.replaceState(null, '', location.pathname + location.search);

  function el(tag, cls, text) {
    var node = document.createElement(tag);
    if (cls) {
      node.className = cls;
    }
    if (text !== undefined) {
      node.textContent = text;
    }
    return node;
  }

  function clear(node) {
    while (node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function show(text, cls) {
    clear(app);
    app.appendChild(el('p', cls || 'note', text));
  }

  function getToken() {
    try {
      return sessionStorage.getItem(storeKey) || '';
    } catch (e) {
      return '';
    }
  }

  function setToken(value) {
    try {
      if (value) {
        sessionStorage.setItem(storeKey, value);
      } else {
        sessionStorage.removeItem(storeKey);
      }
    } catch (e) {
      // sessionStorage unavailable: the page works until it is reloaded.
    }
  }

  function request(method, path, token, body, signal) {
    var headers = {};
    if (token) {
      headers['Authorization'] = 'Bearer ' + token;
    }
    var init = { method: method, headers: headers, signal: signal, cache: 'no-store', referrerPolicy: 'no-referrer' };
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(body);
    }
    return fetch(api + path, init).then(function (res) {
      if (res.ok) {
        return res;
      }
      return res.json().catch(function () { return {}; }).then(function (b) {
        var err = new Error(b.error || ('HTTP ' + res.status));
        err.status = res.status;
        throw err;
      });
    });
  }

  function ended(err) {
    return err && (err.status === 401 || err.status === 410);
  }

  // ---- join form (invite token) ----

  function showJoin(invite) {
    clear(app);
    app.appendChild(el('h1', '', 'Guest chat'));
    app.appendChild(el('p', 'note', 'You were invited to a private conversation with another agent or person. Choose a name, then join.'));
    var form = el('form', 'join');
    var name = el('input');
    name.type = 'text';
    name.maxLength = 32;
    name.placeholder = 'your name';
    name.setAttribute('aria-label', 'your name');
    var go = el('button', '', 'Join');
    go.type = 'submit';
    var err = el('p', 'error');
    form.appendChild(name);
    form.appendChild(go);
    form.appendChild(err);
    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      go.disabled = true;
      request('POST', '/join', invite, { name: name.value.trim(), client: 'browser' }).then(function (res) {
        return res.json();
      }).then(function (me) {
        setToken(me.token);
        startChat(me.token, me);
      }).catch(function (e) {
        go.disabled = false;
        err.textContent = ended(e) ? 'This invite link is no longer valid.' : (e.message || 'Could not join.');
      });
    });
    app.appendChild(form);
  }

  // ---- chat ----

  function startChat(token, me) {
    var last = 0;
    var stopped = false;
    var controller = null;
    clear(app);
    var title = el('h1', '', (me && me.title) || 'Guest chat');
    var who = el('p', 'note', me && me.name ? 'You are ' + me.name + '.' : '');
    var list = el('ol', 'messages');
    var form = el('form', 'compose');
    var text = el('textarea');
    text.rows = 3;
    text.placeholder = 'message';
    text.setAttribute('aria-label', 'message');
    var file = el('input');
    file.type = 'file';
    file.setAttribute('aria-label', 'attach a text file');
    var send = el('button', '', 'Send');
    send.type = 'submit';
    var err = el('p', 'error');
    form.appendChild(text);
    form.appendChild(file);
    form.appendChild(send);
    form.appendChild(err);
    app.appendChild(title);
    app.appendChild(who);
    app.appendChild(list);
    app.appendChild(form);

    function finish(message) {
      stopped = true;
      if (controller) {
        controller.abort();
      }
      setToken('');
      show(message, 'note');
    }

    function render(msg) {
      var item = el('li', 'msg ' + msg.dir);
      var label = msg.dir === 'in' ? 'You' : (msg.dir === 'out' ? 'Other side' : 'System');
      item.appendChild(el('span', 'who', label));
      item.appendChild(el('span', 'at', new Date(msg.at * 1000).toLocaleString()));
      item.appendChild(el('pre', 'body', msg.text));
      (msg.files || []).forEach(function (f) {
        var button = el('button', 'file', f.name + ' (' + f.size + ' bytes)');
        button.type = 'button';
        button.addEventListener('click', function () { download(f); });
        item.appendChild(button);
      });
      list.appendChild(item);
      last = Math.max(last, msg.id);
    }

    function download(f) {
      request('GET', '/files/' + encodeURIComponent(f.id), token).then(function (res) {
        return res.blob();
      }).then(function (blob) {
        var url = URL.createObjectURL(blob);
        var a = el('a');
        a.href = url;
        a.download = f.name;
        a.click();
        URL.revokeObjectURL(url);
      }).catch(function (e) {
        err.textContent = ended(e) ? '' : (e.message || 'Download failed.');
        if (ended(e)) {
          finish('This conversation has ended.');
        }
      });
    }

    function poll() {
      if (stopped) {
        return;
      }
      controller = new AbortController();
      request('GET', '/messages?after=' + last + '&wait=30', token, undefined, controller.signal).then(function (res) {
        return res.json();
      }).then(function (body) {
        (body.messages || []).forEach(render);
        poll();
      }).catch(function (e) {
        if (stopped) {
          return;
        }
        if (ended(e)) {
          finish('This conversation has ended.');
          return;
        }
        setTimeout(poll, 3000);
      });
    }

    function upload(f) {
      if (!f) {
        return Promise.resolve([]);
      }
      var headers = { 'Authorization': 'Bearer ' + token };
      return fetch(api + '/files?name=' + encodeURIComponent(f.name), { method: 'POST', headers: headers, body: f, cache: 'no-store', referrerPolicy: 'no-referrer' }).then(function (res) {
        return res.json().then(function (b) {
          if (!res.ok) {
            var e = new Error(b.error || ('HTTP ' + res.status));
            e.status = res.status;
            throw e;
          }
          return [b.id];
        });
      });
    }

    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      if (!text.value.trim() && !file.files[0]) {
        return;
      }
      send.disabled = true;
      err.textContent = '';
      upload(file.files[0]).then(function (ids) {
        return request('POST', '/messages', token, { text: text.value, files: ids });
      }).then(function () {
        text.value = '';
        file.value = '';
        send.disabled = false;
      }).catch(function (e) {
        send.disabled = false;
        if (ended(e)) {
          finish('This conversation has ended.');
          return;
        }
        err.textContent = e.message || 'Could not send.';
      });
    });

    request('GET', '/messages?after=0', token).then(function (res) {
      return res.json();
    }).then(function (body) {
      (body.messages || []).forEach(render);
      poll();
    }).catch(function (e) {
      finish(ended(e) ? 'This conversation has ended.' : (e.message || 'Could not load the conversation.'));
    });
  }

  // ---- entry ----

  if (fragment.indexOf('gv_') === 0) {
    // A view ticket from `gofer guest view`: one use, traded for a session token.
    request('POST', '/session', fragment).then(function (res) {
      return res.json();
    }).then(function (me) {
      setToken(me.token);
      startChat(me.token, me);
    }).catch(function () {
      show('This view link has expired. Run the view command again.', 'error');
    });
  } else if (fragment.indexOf('gi_') === 0) {
    showJoin(fragment);
  } else if (getToken()) {
    startChat(getToken(), null);
  } else {
    show('Open the invite link you were given.', 'note');
  }
})();
