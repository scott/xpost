// xpost: small progressive enhancements, served from 'self' (strict CSP).
// Everything works without this file except passkey ceremonies, which the
// WebAuthn browser API requires.
document.documentElement.classList.add('js');
document.addEventListener('submit', function (e) {
  var msg = (e.submitter && e.submitter.getAttribute('data-confirm')) || e.target.getAttribute('data-confirm');
  if (msg && !window.confirm(msg)) e.preventDefault();
});
document.addEventListener('click', function (e) {
  var b = e.target.closest('[data-copy]');
  if (!b) return;
  var el = document.getElementById(b.getAttribute('data-copy'));
  if (!el) return;
  el.select();
  if (navigator.clipboard) navigator.clipboard.writeText(el.value).then(function () { b.textContent = 'Copied'; });
});
// Live X-weighted counter. Mirrors internal/weight (the server re-checks on
// save): URLs and {{blog_url}} count 23, CJK and emoji 2, joiners 0.
(function () {
  var scheme = /\bhttps?:\/\/[^\s]+/gi, bare = /\b(?:[a-z0-9-]+\.)+[a-z]{2,}(?:\/[^\s]*)?/gi, dotted = /^https?:\/\/(?:[^\/\s@]+@)?(?:[a-z0-9-]+\.)+[a-z]{2,}(?::\d+)?(?:[\/?#]|$)/i;
  function cw(c) {
    if (c <= 4351 || (c >= 8192 && c <= 8205 && c !== 0x200D) || (c >= 8208 && c <= 8223) || (c >= 8242 && c <= 8247)) return 1;
    if (c === 0x200D || (c >= 0xFE00 && c <= 0xFE0F)) return 0;
    return 2;
  }
  function chars(s) { var n = 0; for (var ch of s) n += cw(ch.codePointAt(0)); return n; }
  function count(t) {
    var n = 0, urls = 0;
    t = t.split('{{blog_url}}');
    n += (t.length - 1) * 23; urls += t.length - 1; t = t.join(' ');
    var rest = t.replace(scheme, function (u) {
      var tr = u.replace(/[.,;:!?)\]}'"]+$/, '');
      n += chars(u.slice(tr.length));
      n += dotted.test(tr) ? 23 : Math.max(chars(tr), 23); urls++; return ' ';
    });
    rest = rest.replace(bare, function (u) { n += Math.max(chars(u), 23); urls++; return ' '; });
    return { n: n + chars(rest) - urls, urls: urls };
  }
  var form = document.querySelector('form[data-edit]');
  if (!form) return;
  if (form.hasAttribute('data-li')) {
    var lilimit = +form.getAttribute('data-limit') || 3000;
    function u16(s) {
      var n = 0;
      for (var ch of s) n += ch.codePointAt(0) > 65535 ? 2 : 1;
      return n;
    }
    function lisync() {
      var ta = form.querySelector('textarea[name=text]');
      var ctr = form.querySelector('[data-counter]');
      if (!ta || !ctr) return;
      var n = u16(ta.value), pct = Math.min(100, Math.round(n * 100 / lilimit)), isOver = n > lilimit;
      var el = ctr.querySelector('[data-n]');
      if (el) el.textContent = n + ' / ' + lilimit;
      var ring = ctr.querySelector('.ring');
      if (ring) { ring.className = 'ring p' + pct; ring.style.setProperty('--p', pct); }
      var note = ctr.querySelector('.note');
      if (note) note.textContent = isOver ? (n - lilimit) + ' over' : (lilimit - n) + ' left';
      ctr.classList.toggle('over', isOver);
      var part = ctr.closest('.part');
      if (part) part.classList.toggle('over', isOver);
    }
    form.addEventListener('input', lisync);
    lisync();
    return;
  }
  var limit = +form.getAttribute('data-limit') || 280;
  var compose = form.hasAttribute('data-compose'), warnAt = +form.getAttribute('data-warn') || 0;
  function sync() {
    var over = 0, any = false, empty = 0;
    form.querySelectorAll('[data-part]').forEach(function (part) {
      var ta = part.querySelector('textarea'), ctr = part.querySelector('[data-counter]');
      if (!ta || !ctr) return;
      var c = count(ta.value);
      ctr.querySelector('[data-n]').textContent = c.n + ' / ' + limit;
      ctr.querySelector('.ring').style.setProperty('--p', Math.min(100, Math.round(c.n * 100 / limit)));
      var note = ctr.querySelector('.note');
      var isOver = c.n > limit, n = +part.getAttribute('data-part');
      ctr.classList.toggle('over', isOver);
      part.classList.toggle('over', isOver);
      if (isOver && !over) over = n;
      if (!compose) {
        if (note) note.textContent = isOver ? (c.n - limit) + ' over. CJK and emoji count 2 each.' : (c.urls ? 'Links count as 23' : (limit - c.n) + ' left');
        return;
      }
      var warn = !isOver && warnAt && c.n > warnAt;
      ctr.classList.toggle('warn', !!warn);
      if (note) note.textContent = isOver ? (c.n - limit) + ' over' : (c.n ? (limit - c.n) + ' left' : '');
      var has = ta.value.trim() !== '' || +part.getAttribute('data-imgs') > 0;
      if (has) any = true; else if (!empty) empty = n;
      var row = part.parentNode.querySelector('[data-mini]');
      if (row) {
        row.querySelector('b').textContent = c.n;
        row.querySelector('.ring').style.setProperty('--p', Math.min(100, Math.round(c.n * 100 / limit)));
        row.classList.toggle('over', isOver);
        row.classList.toggle('warn', !!warn);
      }
    });
    var why = document.querySelector('[data-why]');
    if (compose) {
      // Text reasons are live; the others (time, spacing, cap) are from the
      // last server render, and the server checks everything again.
      var text = !any ? 'Write something to schedule' : over ? 'Part ' + over + ' is over ' + limit : empty ? 'Part ' + empty + ' is empty. Write it or remove it' : '';
      form.querySelectorAll('[data-gate]').forEach(function (b) {
        var other = b.getAttribute('data-other') || '', tail = b.getAttribute('data-tail') || '';
        var r = text && tail && over ? text + ' and ' + tail : (text || other);
        if (b.getAttribute('data-gate') === 'draft' && text) r = text.replace('to schedule', 'to save');
        b.disabled = !!r;
        if (b.getAttribute('data-gate') === 'schedule' && why) why.textContent = r;
      });
      return;
    }
    form.querySelectorAll('[data-save]').forEach(function (b) { b.disabled = !!over; });
    if (why) why.textContent = over ? 'Fix part ' + over + ' to save' : '';
  }
  form.addEventListener('input', sync);
  sync();
})();
// Composer: Cancel asks first when there is text; part rows open in
// place on a phone; account, time and image changes refresh the checks.
(function () {
  document.querySelectorAll('form[data-compose]').forEach(function (f) {
    if (f.id === 'cf') return;
    f.addEventListener('change', function (e) {
      if (!e.target.matches('[data-refresh]')) return;
      var b = f.querySelector('button[value=check]');
      if (b) { if (f.requestSubmit) f.requestSubmit(b); else b.click(); }
    });
  });
  var form = document.getElementById('cf');
  if (!form || !form.hasAttribute('data-compose')) return;
  function dirty() {
    var d = !!form.querySelector('.imgrow');
    form.querySelectorAll('textarea').forEach(function (t) { if (t.value.trim()) d = true; });
    return d;
  }
  document.addEventListener('click', function (e) {
    var c = e.target.closest('[data-cancel]');
    if (c) {
      e.preventDefault();
      if (!dirty() || window.confirm('Discard this post? What you wrote is not saved.')) window.location.href = form.getAttribute('data-back');
      return;
    }
    var o = e.target.closest('[data-open]');
    if (o && form.contains(o)) {
      e.preventDefault();
      var i = o.getAttribute('data-open');
      form.querySelectorAll('[data-cpart]').forEach(function (p) { p.classList.toggle('open', p.getAttribute('data-cpart') === i); });
      form.querySelector('input[name=active]').value = i;
      var ta = document.getElementById('text_' + i);
      if (ta) ta.focus();
    }
  });
  form.addEventListener('change', function (e) {
    if (!e.target.matches('[data-refresh]')) return;
    var b = form.querySelector('button[value=check]');
    if (form.requestSubmit) form.requestSubmit(b); else b.click();
  });
  var when = form.querySelector('details[data-ok]');
  if (when && window.matchMedia('(max-width: 760px)').matches) when.removeAttribute('open');
})();
// Passkeys (WebAuthn). Options arrive as JSON with base64url fields; the
// response goes back as a form field so CSRF works as usual.
(function () {
  if (!window.PublicKeyCredential || !navigator.credentials) {
    document.querySelectorAll('[data-passkey-msg]').forEach(function (el) { el.textContent = 'This browser does not support passkeys.'; });
    return;
  }
  function unb64u(s) {
    s = s.replace(/-/g, '+').replace(/_/g, '/');
    while (s.length % 4) s += '=';
    var bin = atob(s), out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  }
  function b64u(buf) {
    var b = new Uint8Array(buf), s = '';
    for (var i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }
  function decode(pk) {
    pk.challenge = unb64u(pk.challenge);
    if (pk.user) pk.user.id = unb64u(pk.user.id);
    (pk.excludeCredentials || []).forEach(function (c) { c.id = unb64u(c.id); });
    (pk.allowCredentials || []).forEach(function (c) { c.id = unb64u(c.id); });
    return pk;
  }
  function encode(cred) {
    var r = cred.response, out = { id: cred.id, rawId: b64u(cred.rawId), type: cred.type, response: { clientDataJSON: b64u(r.clientDataJSON) },
      clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {} };
    if (cred.authenticatorAttachment) out.authenticatorAttachment = cred.authenticatorAttachment;
    if (r.attestationObject) {
      out.response.attestationObject = b64u(r.attestationObject);
      if (r.getTransports) out.response.transports = r.getTransports();
    } else {
      out.response.authenticatorData = b64u(r.authenticatorData);
      out.response.signature = b64u(r.signature);
      if (r.userHandle) out.response.userHandle = b64u(r.userHandle);
    }
    return JSON.stringify(out);
  }
  function post(url, data) {
    return fetch(url, { method: 'POST', credentials: 'same-origin', headers: { Accept: 'application/json' }, body: new URLSearchParams(data) })
      .then(function (res) {
        return res.json().catch(function () { return { error: 'Something went wrong. Try again.' }; }).then(function (j) {
          if (!res.ok) throw new Error(j.error || 'Something went wrong. Try again.');
          return j;
        });
      });
  }
  function say(msg) { var el = document.querySelector('[data-passkey-msg]'); if (el) el.textContent = msg; }
  function friendly(err) {
    if (err && err.name === 'NotAllowedError') return 'Cancelled, or no xpost passkey on this device.';
    if (err && err.name === 'InvalidStateError') return 'This device already has an xpost passkey for you.';
    return (err && err.message) || 'That did not work. Try again.';
  }
  document.querySelectorAll('[data-passkey-login]').forEach(function (btn) {
    btn.disabled = false;
    btn.addEventListener('click', function () {
      var csrf = btn.getAttribute('data-csrf');
      say('');
      post('/login/passkey/begin', { csrf: csrf }).then(function (o) {
        return navigator.credentials.get({ publicKey: decode(o.publicKey) });
      }).then(function (cred) {
        return post('/login/passkey/finish', { csrf: csrf, credential: encode(cred) });
      }).then(function (j) { window.location = j.next || '/queue'; }).catch(function (err) { say(friendly(err)); });
    });
  });
  document.querySelectorAll('[data-passkey-register]').forEach(function (btn) {
    btn.disabled = false;
    btn.addEventListener('click', function () {
      var csrf = btn.getAttribute('data-csrf');
      var name = (document.querySelector('[data-passkey-name]') || {}).value || '';
      say('');
      post('/passkeys/begin', { csrf: csrf }).then(function (o) {
        return navigator.credentials.create({ publicKey: decode(o.publicKey) });
      }).then(function (cred) {
        return post('/passkeys/finish', { csrf: csrf, name: name, credential: encode(cred) });
      }).then(function (j) { window.location = j.next || '/security'; }).catch(function (err) { say(friendly(err)); });
    });
  });
})();
// Rewrite note counter, and Settings: Save for a new webhook waits for both fields.
(function () {
  document.querySelectorAll('textarea[data-count]').forEach(function (ta) {
    var out = document.getElementById(ta.getAttribute('data-count'));
    if (!out) return;
    var max = ta.maxLength > 0 ? ta.maxLength : 280;
    function upd() { out.textContent = Array.from(ta.value).length + ' / ' + max; }
    ta.addEventListener('input', upd); upd();
  });
  document.querySelectorAll('[data-needs]').forEach(function (btn) {
    var id = btn.getAttribute('data-needs');
    var url = document.getElementById('url' + id), key = document.getElementById('key' + id);
    if (!url || !key) return;
    function upd() { btn.disabled = !(url.value.trim() && key.value.trim()); }
    url.addEventListener('input', upd); key.addEventListener('input', upd); upd();
  });
})();
// Banned topic chips: Add topic adds a chip without leaving the form, and
// tapping a chip removes it. Without scripts, unchecking a chip removes the
// topic on Save, and Add topic saves.
document.querySelectorAll('[data-topics]').forEach(function (fs) {
  var box = fs.querySelector('[data-tchips]'), inp = fs.querySelector('[data-topicnew]'), tpl = fs.querySelector('template[data-tchip]');
  if (!box || !inp || !tpl) return;
  function add() {
    var seen = {};
    box.querySelectorAll('input[name=topic]').forEach(function (c) { seen[c.value.toLowerCase()] = true; });
    inp.value.split(/[,\n]/).forEach(function (t) {
      t = t.trim().replace(/\s+/g, ' ');
      if (!t || seen[t.toLowerCase()]) return;
      seen[t.toLowerCase()] = true;
      var chip = tpl.content.firstElementChild.cloneNode(true);
      chip.querySelector('input').value = t;
      chip.querySelector('.tt').textContent = t;
      chip.querySelector('.tx').title = 'Remove ' + t;
      box.appendChild(chip);
    });
    var none = box.querySelector('[data-tnone]');
    if (none && box.querySelector('.tchip')) none.remove();
    inp.value = '';
    inp.focus();
  }
  fs.querySelector('[data-addtopic]').addEventListener('click', function (e) { e.preventDefault(); add(); });
  inp.addEventListener('keydown', function (e) { if (e.key === 'Enter') { e.preventDefault(); add(); } });
  box.addEventListener('change', function (e) {
    var c = e.target.closest('input[name=topic]');
    if (c && !c.checked) c.closest('.tchip').remove();
  });
});
// Cmd+Enter (Mac) or Ctrl+Enter submits the textarea's form through its
// [data-primary-submit] button (or its only submit button), so validation
// and submit handlers run as for a click. Plain Enter still adds a newline.
(function () {
  var mac = /Mac|iPhone|iPad|iPod/.test(navigator.platform || navigator.userAgent || '');
  document.querySelectorAll('[data-kbd-hint]').forEach(function (h) {
    h.textContent = (mac ? '\u2318\u21b5 ' : 'Ctrl+Enter ') + h.getAttribute('data-kbd-hint');
    h.hidden = false;
  });
  function primary(form) {
    var b = form.querySelector('[data-primary-submit]');
    if (b) return b;
    var all = [].filter.call(form.elements, function (el) { return el.matches('button:not([type=button]):not([type=reset]), input[type=submit]') && !el.classList.contains('vh'); });
    return all.length === 1 ? all[0] : null;
  }
  var last = new WeakMap();
  window.addEventListener('pageshow', function () { document.querySelectorAll('form[data-kbd-sent]').forEach(function (f) { f.removeAttribute('data-kbd-sent'); }); });
  document.addEventListener('submit', function (e) { last.set(e.target, e); });
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Enter' || e.isComposing || e.keyCode === 229 || e.repeat) return;
    if (!(mac ? e.metaKey : e.ctrlKey) || e.altKey || e.shiftKey) return;
    var t = e.target;
    if (!t || t.tagName !== 'TEXTAREA' || t.readOnly || t.disabled || !t.form) return;
    var form = t.form, b = primary(form);
    e.preventDefault();
    if (!b || b.disabled || form.hasAttribute('data-kbd-sent')) return;
    form.setAttribute('data-kbd-sent', '');
    last.delete(form);
    if (form.requestSubmit) form.requestSubmit(b); else b.click();
    // A blocked submit (invalid field, a declined confirm) frees the form again.
    setTimeout(function () { var ev = last.get(form); if (!ev || ev.defaultPrevented) form.removeAttribute('data-kbd-sent'); }, 0);
  });
})();
// Open on X (issue #60): open the x.com tab right inside the click (so no
// popup blocker fires), record the open with fetch, then swap this card or
// the approve flash into its opened state with no reload. If the browser
// blocks the tab, the form submits normally (POST, then a redirect to X).
(function () {
  if (!window.fetch || !window.DOMParser || !window.FormData) return;
  document.addEventListener('submit', function (e) {
    var form = e.target;
    if (e.defaultPrevented || !form.matches || !form.matches('form[data-openx]')) return;
    var url = form.getAttribute('data-openx');
    if (!/^https?:\/\//i.test(url || '')) return;
    e.preventDefault();
    // 'noopener' as a feature makes window.open return null, so open plainly
    // and cut the opener link by hand; null then really means blocked.
    var w = window.open(url, '_blank');
    if (!w) { form.submit(); return; }
    try { w.opener = null; } catch (err) {}
    var btns = form.querySelectorAll('button');
    btns.forEach(function (b) { b.disabled = true; });
    fetch(form.action, {method: 'POST', body: new FormData(form), credentials: 'same-origin',
      headers: {'X-Xpost-Open': '1', 'Accept': 'application/json'}})
      .then(function (r) { return r.json().then(function (j) { if (!r.ok || !j.ok) throw new Error(j.error || 'failed'); return j; }); })
      .then(function (j) {
        return fetch(location.pathname + location.search, {credentials: 'same-origin', headers: {'X-Xpost-Live': '1'}, cache: 'no-store'})
          .then(function (r) { if (!r.ok || r.redirected) throw new Error('page'); return r.text(); })
          .then(function (t) {
            var doc = new DOMParser().parseFromString(t, 'text/html');
            ['d' + j.id, 'rflash'].forEach(function (id) {
              var el = document.getElementById(id), ne = doc.getElementById(id);
              if (el && ne) el.replaceWith(ne);
            });
          });
      })
      .catch(function () { location.reload(); })
      .then(function () { btns.forEach(function (b) { if (b.isConnected) b.disabled = false; }); });
  });
})();
// Reject panel: replaces the Reject button in place with a reason dropdown;
// choosing "Explain reason..." reveals and focuses the text field.
(function () {
  function sync(form) {
    var sel = form.querySelector('[data-reject-select]');
    if (!sel) return;
    form.classList.toggle('rej-custom-open', sel.value === 'custom');
  }
  function close(d) {
    var form = d.querySelector('.rejform');
    if (form) { form.reset(); sync(form); }
    d.open = false;
    var sum = d.querySelector('summary');
    if (sum) sum.focus();
  }
  function syncAll() { document.querySelectorAll('.rejform').forEach(sync); }
  syncAll();
  window.addEventListener('pageshow', syncAll);
  document.addEventListener('toggle', function (e) {
    var d = e.target;
    if (!d || !d.matches || !d.matches('details.rej')) return;
    var form = d.querySelector('.rejform');
    if (form) sync(form);
    if (d.open) {
      var sel = d.querySelector('[data-reject-select]');
      if (sel) sel.focus();
    }
  }, true);
  document.addEventListener('change', function (e) {
    var sel = e.target;
    if (!sel || !sel.matches || !sel.matches('[data-reject-select]')) return;
    var form = sel.closest('.rejform');
    if (!form) return;
    sync(form);
    if (sel.value === 'custom') {
      var ta = form.querySelector('textarea[name=reason]');
      if (ta) ta.focus();
    }
  });
  document.addEventListener('click', function (e) {
    var btn = e.target.closest('[data-reject-cancel]');
    if (!btn) return;
    var d = btn.closest('details.rej');
    if (d) close(d);
  });
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape') return;
    var d = e.target && e.target.closest && e.target.closest('details.rej[open]');
    if (!d) return;
    e.preventDefault();
    close(d);
  });
})();

// Full-day schedule scroller. The minute being viewed is remembered in
// sessionStorage, which belongs to this tab only: a new tab starts centered
// on now (today) or noon (any other day). After the owner scrolls, nothing
// recenters that view, including a live refresh. Return to now is explicit.
(function () {
  var KEY = 'xpost.dayView', POSTS = 'xpost.dayPosts';
  var ignore = 0, drag = null, boots = typeof WeakMap === 'function' ? new WeakMap() : null;
  function scroller() { return document.querySelector('[data-day-scroller]'); }
  function visible(sc) { return sc.getClientRects().length > 0 && sc.clientWidth > 40; }
  function load(key) { try { return JSON.parse(sessionStorage.getItem(key) || 'null'); } catch (e) { return null; } }
  function save(key, v) { try { sessionStorage.setItem(key, JSON.stringify(v)); } catch (e) {} }
  function hold() { ignore++; setTimeout(function () { ignore = Math.max(0, ignore - 1); }, 120); }
  function nowUnix(sc) {
    var server = +sc.getAttribute('data-now-unix'), client = Date.now() / 1000;
    if (boots) {
      var b = boots.get(sc);
      if (!b) { b = {server: server, client: client}; boots.set(sc, b); }
      return b.server + (Date.now() / 1000 - b.client);
    }
    return server;
  }
  function nowMin(sc) {
    var span = +sc.getAttribute('data-span');
    var min = (nowUnix(sc) - +sc.getAttribute('data-start')) / 60;
    if (min < 0) min = 0;
    if (min > span) min = span;
    return min;
  }
  function targetLeft(sc, min) {
    var span = +sc.getAttribute('data-span');
    if (min < 0) min = 0;
    if (min > span) min = span;
    var x = min * +sc.getAttribute('data-px-num') / +sc.getAttribute('data-px-den');
    var max = Math.max(0, sc.scrollWidth - sc.clientWidth);
    var left = x - sc.clientWidth / 2;
    if (left < 0) left = 0;
    if (left > max) left = max;
    return left;
  }
  function center(sc, min) { sc.scrollLeft = targetLeft(sc, min); }
  function viewedMin(sc) {
    var span = +sc.getAttribute('data-span');
    var mid = sc.scrollLeft + sc.clientWidth / 2;
    var min = Math.round(mid * +sc.getAttribute('data-px-den') / +sc.getAttribute('data-px-num'));
    if (min < 0) min = 0;
    if (min > span) min = span;
    return min;
  }
  var civils = {};
  function civilFmt(zone) {
    if (!civils[zone]) {
      try {
        civils[zone] = new Intl.DateTimeFormat('en-US', {
          timeZone: zone, hourCycle: 'h23', hour: '2-digit', minute: '2-digit', timeZoneName: 'shortOffset'
        });
      } catch (e) { return null; }
    }
    return civils[zone];
  }
  // civil is the wall clock at an instant in the owner's zone: minutes from
  // local midnight (0-1439) and the UTC offset in minutes. The two 1:30s on
  // a fall-back day share hm and differ in off.
  function civil(unix, zone) {
    var fmt = civilFmt(zone);
    if (!fmt) return {hm: 0, off: 0};
    var hour = 0, minute = 0, name = '', parts;
    try { parts = fmt.formatToParts(new Date(unix * 1000)); } catch (e) { return {hm: 0, off: 0}; }
    for (var i = 0; i < parts.length; i++) {
      if (parts[i].type === 'hour') hour = +parts[i].value;
      else if (parts[i].type === 'minute') minute = +parts[i].value;
      else if (parts[i].type === 'timeZoneName') name = parts[i].value;
    }
    if (hour === 24) hour = 0;
    var off = 0, m = /GMT([+-])(\d+)(?::(\d+))?/.exec(name);
    if (m) off = (m[1] === '-' ? -1 : 1) * ((+m[2]) * 60 + (+m[3] || 0));
    return {hm: hour * 60 + minute, off: off};
  }
  function wallFromElapsed(sc, elapsed) {
    var unix = +sc.getAttribute('data-start') + elapsed * 60;
    var zone = sc.getAttribute('data-zone');
    var w = civil(unix, zone);
    var prev = civil(unix - 3600, zone);
    return {wall: w.hm, fold: (w.hm === prev.hm && w.off !== prev.off) ? 1 : 0};
  }
  // Date changes keep the displayed clock, not the elapsed minute. A fall-back
  // noon is 13 hours after midnight; carrying that elapsed minute onto a
  // normal day would open 1 PM. fold keeps the second copy of a repeated hour
  // when the day in between shows that clock only once.
  function remember(sc, elapsed) {
    var w = wallFromElapsed(sc, elapsed);
    var prev = load(KEY);
    if (w.fold === 0 && prev && prev.wall === w.wall && prev.fold) {
      var unix = +sc.getAttribute('data-start') + elapsed * 60;
      var zone = sc.getAttribute('data-zone');
      var nxt = civil(unix + 3600, zone), earlier = civil(unix - 3600, zone);
      var ambiguous = (nxt.hm === w.wall && nxt.off !== w.off) || (earlier.hm === w.wall && earlier.off !== w.off);
      if (!ambiguous) w.fold = prev.fold;
    }
    save(KEY, {wall: w.wall, fold: w.fold, date: sc.getAttribute('data-date'), elapsed: elapsed});
  }
  function resolveWall(sc, wall, fold) {
    var start = +sc.getAttribute('data-start');
    var span = +sc.getAttribute('data-span');
    var zone = sc.getAttribute('data-zone');
    var best = 0, bestDist = 1e9, matches = [], seen = {};
    for (var m = 0; m <= span; m++) {
      var w = civil(start + m * 60, zone);
      var f = seen[w.hm] ? 1 : 0;
      seen[w.hm] = 1;
      var dist = Math.abs(w.hm - wall);
      if (dist < bestDist || dist === bestDist) { bestDist = dist; best = m; }
      if (w.hm === wall) matches.push({m: m, fold: f});
    }
    var pick = null;
    for (var i = 0; i < matches.length; i++) if (matches[i].fold === (fold || 0)) pick = matches[i];
    if (!pick && matches.length) pick = matches[0];
    return pick ? pick.m : best;
  }
  function clearParam(name) {
    try {
      var u = new URL(location.href);
      if (!u.searchParams.has(name)) return;
      u.searchParams.delete(name);
      history.replaceState(null, '', u.pathname + u.search + u.hash);
    } catch (e) {}
  }
  function focusURL(id) {
    var kind = '', acct = '';
    try {
      var p = new URLSearchParams(location.search);
      kind = p.get('kind') || '';
      acct = p.get('account') || '';
    } catch (e) {}
    var q = 'focus=' + id;
    if (kind) q += '&kind=' + encodeURIComponent(kind);
    if (acct) q += '&account=' + encodeURIComponent(acct);
    return '/schedule?' + q;
  }
  function barOf(sc) { return sc.parentNode ? sc.parentNode.querySelector('[data-day-bar]') : null; }
  function syncThumb(sc) {
    var bar = barOf(sc), thumb = bar && bar.querySelector('[data-day-thumb]');
    if (!thumb || !visible(sc)) return;
    var w = bar.getBoundingClientRect().width;
    if (w < 1) return;
    bar.setAttribute('viewBox', '0 0 ' + w.toFixed(2) + ' 18');
    var sw = sc.scrollWidth, cw = sc.clientWidth;
    var tw = Math.max(64, sw > 0 ? w * cw / sw : w);
    if (tw > w) tw = w;
    var max = Math.max(0, sw - cw);
    var x = max <= 0 ? 0 : (sc.scrollLeft / max) * (w - tw);
    thumb.setAttribute('x', x.toFixed(2));
    thumb.setAttribute('width', tw.toFixed(2));
  }
  function label(sc) {
    var b = document.querySelector('[data-day-act]');
    if (!b || b.tagName === 'A' || sc.getAttribute('data-today') !== '1') return;
    var demo = sc.getAttribute('data-demo') === '1';
    if (Math.abs(sc.scrollLeft - targetLeft(sc, nowMin(sc))) < 2) {
      b.textContent = demo ? 'At example now' : 'At now';
      b.disabled = true;
      b.classList.remove('backnow');
    } else {
      b.textContent = 'Return to now';
      b.disabled = false;
      b.classList.add('backnow');
    }
  }
  function placeNow(sc) {
    var g = sc.querySelector('[data-now-line]');
    if (g) {
      var x = (nowUnix(sc) - +sc.getAttribute('data-start')) / 60 * +sc.getAttribute('data-px-num') / +sc.getAttribute('data-px-den');
      g.setAttribute('transform', 'translate(' + x.toFixed(1) + ' 0)');
    }
    var text = document.querySelector('[data-now-text]');
    var zone = sc.getAttribute('data-zone');
    if (!text || !zone || !window.Intl || !window.Intl.DateTimeFormat) return;
    try {
      var fmt = new Intl.DateTimeFormat('en-US', {timeZone: zone, hour: 'numeric', minute: '2-digit'});
      var prefix = sc.getAttribute('data-demo') === '1' ? 'Example now ' : 'Now ';
      text.textContent = prefix + fmt.format(new Date(nowUnix(sc) * 1000));
    } catch (e) {}
  }
  function offscreen(sc, x) {
    return x < sc.scrollLeft + 12 || x > sc.scrollLeft + sc.clientWidth - 12;
  }
  function notePosts(sc, fromLive) {
    var date = sc.getAttribute('data-date');
    var prev = load(POSTS);
    var cur = {}, moved = null;
    var nodes = sc.querySelectorAll('[data-post]');
    for (var i = 0; i < nodes.length; i++) {
      var el = nodes[i], id = el.getAttribute('data-post'), min = +el.getAttribute('data-min');
      cur[id] = min;
      if (!prev || prev.date !== date || !prev.posts || !(id in prev.posts) || prev.posts[id] === min) continue;
      if (offscreen(sc, +el.getAttribute('data-x'))) moved = {id: id, was: prev.posts[id]};
    }
    if (!moved && fromLive && prev && prev.date === date && prev.posts) {
      for (var pid in prev.posts) {
        if (!(pid in cur)) { moved = {id: pid, gone: true}; break; }
      }
    }
    if (moved && !moved.gone) cur[moved.id] = moved.was;
    save(POSTS, {date: date, posts: cur});
    var btn = document.querySelector('[data-show-moved]');
    if (!btn) return;
    if (moved) { btn.hidden = false; btn.setAttribute('data-moved-id', moved.id); }
    else if (!btn.getAttribute('data-moved-id')) { btn.hidden = true; }
  }
  // A reschedule redirect names the post. Show the control when it left this
  // day or sits outside the view the owner already had. An on-screen move
  // stays put and the control stays hidden.
  function armMoved(sc) {
    var btn = document.querySelector('[data-show-moved]');
    if (!btn) return;
    var id = '';
    try { id = new URLSearchParams(location.search).get('moved') || ''; } catch (e) {}
    if (!/^\d+$/.test(id)) id = btn.getAttribute('data-moved-id') || '';
    if (!/^\d+$/.test(id)) return;
    btn.setAttribute('data-moved-id', id);
    var el = sc.querySelector('[data-post="' + id + '"]');
    if (!el || offscreen(sc, +el.getAttribute('data-x'))) btn.hidden = false;
    else { btn.hidden = true; clearParam('moved'); }
  }
  function openAt(sc) {
    if (sc.getAttribute('data-focus') === '1' && sc.getAttribute('data-focus-min') !== null) {
      var fm = +sc.getAttribute('data-focus-min');
      hold();
      center(sc, fm);
      remember(sc, fm);
      clearParam('focus');
      return;
    }
    var st = load(KEY), min;
    if (st && st.now) min = sc.getAttribute('data-today') === '1' ? nowMin(sc) : +sc.getAttribute('data-noon');
    else if (st && st.date === sc.getAttribute('data-date') && typeof st.elapsed === 'number' && isFinite(st.elapsed)) min = st.elapsed;
    else if (st && typeof st.wall === 'number' && isFinite(st.wall)) min = resolveWall(sc, st.wall, st.fold || 0);
    else if (sc.getAttribute('data-today') === '1') min = nowMin(sc);
    else min = +sc.getAttribute('data-noon');
    hold();
    center(sc, min);
    remember(sc, min);
  }
  function apply(sc, fromLive) {
    if (!sc || sc.getAttribute('data-day-ready') === '1' || !visible(sc)) return;
    sc.setAttribute('data-day-ready', '1');
    sc.addEventListener('scroll', function () {
      syncThumb(sc);
      if (ignore || !visible(sc)) return;
      remember(sc, viewedMin(sc));
      label(sc);
    });
    sc.addEventListener('keydown', function (e) {
      var step = +sc.getAttribute('data-px-num') || 64;
      var page = Math.max(step * 4, sc.clientWidth * 0.8);
      var delta = 0;
      if (e.key === 'ArrowRight') delta = e.shiftKey ? page : step;
      else if (e.key === 'ArrowLeft') delta = e.shiftKey ? -page : -step;
      else if (e.key === 'PageDown') delta = page;
      else if (e.key === 'PageUp') delta = -page;
      else if (e.key === 'Home') { sc.scrollLeft = 0; e.preventDefault(); return; }
      else if (e.key === 'End') { sc.scrollLeft = sc.scrollWidth; e.preventDefault(); return; }
      else return;
      sc.scrollLeft += delta;
      e.preventDefault();
    });
    var bar = barOf(sc);
    if (bar) {
      bar.addEventListener('pointerdown', function (e) {
        var thumb = bar.querySelector('[data-day-thumb]');
        var r = bar.getBoundingClientRect();
        var x = e.clientX - r.left;
        var tx = +thumb.getAttribute('x'), tw = +thumb.getAttribute('width');
        if (x < tx || x > tx + tw) {
          var span = Math.max(1, r.width - tw);
          sc.scrollLeft = ((x - tw / 2) / span) * Math.max(0, sc.scrollWidth - sc.clientWidth);
          tx = +thumb.getAttribute('x');
        }
        drag = {dx: x - tx};
        if (bar.setPointerCapture) bar.setPointerCapture(e.pointerId);
        e.preventDefault();
      });
      bar.addEventListener('pointermove', function (e) {
        if (!drag) return;
        var thumb = bar.querySelector('[data-day-thumb]');
        var r = bar.getBoundingClientRect();
        var tw = +thumb.getAttribute('width');
        var x = e.clientX - r.left - drag.dx;
        var span = Math.max(1, r.width - tw);
        if (x < 0) x = 0;
        if (x > r.width - tw) x = r.width - tw;
        sc.scrollLeft = (x / span) * Math.max(0, sc.scrollWidth - sc.clientWidth);
      });
      bar.addEventListener('pointerup', function () { drag = null; });
      bar.addEventListener('pointercancel', function () { drag = null; });
    }
    openAt(sc);
    notePosts(sc, fromLive);
    armMoved(sc);
    placeNow(sc);
    syncThumb(sc);
    label(sc);
  }
  document.addEventListener('click', function (e) {
    if (!e.target.closest) return;
    var moved = e.target.closest('[data-show-moved]');
    if (moved) {
      var sc = scroller();
      var id = moved.getAttribute('data-moved-id') || '';
      var el = sc && /^\d+$/.test(id) ? sc.querySelector('[data-post="' + id + '"]') : null;
      if (!el) {
        if (/^\d+$/.test(id)) location.href = focusURL(id);
        return;
      }
      var min = +el.getAttribute('data-min');
      hold();
      center(sc, min);
      remember(sc, min);
      var posts = load(POSTS);
      if (posts && posts.posts) { posts.posts[id] = min; save(POSTS, posts); }
      moved.hidden = true;
      clearParam('moved');
      label(sc);
      syncThumb(sc);
      return;
    }
    var act = e.target.closest('[data-day-act]');
    if (!act) return;
    var sc2 = scroller();
    if (!sc2) return;
    if (act.tagName === 'A') { save(KEY, {now: true}); return; }
    e.preventDefault();
    if (sc2.getAttribute('data-today') !== '1') return;
    var m = nowMin(sc2);
    hold();
    center(sc2, m);
    remember(sc2, m);
    label(sc2);
    syncThumb(sc2);
  });
  window.addEventListener('resize', function () {
    var sc = scroller();
    if (!sc || !visible(sc)) return;
    if (sc.getAttribute('data-day-ready') !== '1') { apply(sc, false); return; }
    var st = load(KEY);
    var again = null;
    if (st && st.date === sc.getAttribute('data-date') && typeof st.elapsed === 'number') again = st.elapsed;
    else if (st && typeof st.wall === 'number') again = resolveWall(sc, st.wall, st.fold || 0);
    if (again === null) return;
    hold();
    center(sc, again);
    syncThumb(sc);
    label(sc);
  });
  setInterval(function () {
    var sc = scroller();
    if (!sc || sc.getAttribute('data-day-ready') !== '1') return;
    placeNow(sc);
    label(sc);
  }, 30000);
  function boot() {
    apply(scroller(), false);
    var root = document.getElementById('main') || document.body;
    if (window.MutationObserver) new MutationObserver(function () { apply(scroller(), true); }).observe(root, {childList: true, subtree: true});
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot);
  else boot();
})();
