// AutoPanel's site kit: the search page. It looks through one file of the site's
// public documents, in the reader's browser. The words looked for are in the part
// of the address after "#", which a browser sends to nobody, and nothing is stored.
//
// Nothing of that file is ever markup: every string goes on the page as text.
//
// Decision: docs/decisions/site.md#a-search-reads-a-file-that-no-theme-had-a-hand-in
(function () {
  "use strict";

  var root = document.getElementById("search");
  if (!root) {
    return;
  }
  var say = root.dataset;
  var most = 20; // results shown
  var around = 160; // letters of a line shown around what was found

  // Scripts written without spaces between words (Chinese, Japanese, Thai, Lao,
  // Burmese, Khmer), and Hangul, whose words carry their particles: there a word may
  // stand anywhere in another.
  var joined = /[\u0e00-\u0eff\u1000-\u109f\u1780-\u17ff\u1100-\u11ff\u3040-\u30ff\u3130-\u318f\u3400-\u4dbf\u4e00-\u9fff\uac00-\ud7af\uf900-\ufaff]/;
  var letter = /[\p{L}\p{N}\p{M}]/u;

  function fold(s) {
    return s.normalize("NFC").toLowerCase();
  }

  // find is where word begins in text, as a word of it (or, when it is the last one
  // typed, as the beginning of one); -1 for nowhere.
  function find(text, word, whole) {
    for (var at = text.indexOf(word); at >= 0; at = text.indexOf(word, at + 1)) {
      if (joined.test(word)) {
        return at;
      }
      var end = at + word.length;
      if ((at === 0 || !letter.test(text.charAt(at - 1))) && (!whole || end === text.length || !letter.test(text.charAt(end)))) {
        return at;
      }
    }
    return -1;
  }

  // look answers the documents that hold every word, the best first: by where the
  // words are, a title before a heading before the text, then as the site has them.
  function look(docs, words) {
    var found = [];
    docs.forEach(function (d, order) {
      var score = 0;
      for (var i = 0; i < words.length; i++) {
        var whole = i < words.length - 1;
        if (find(d.title, words[i], whole) >= 0) {
          score += 100;
        } else if (find(d.headings, words[i], whole) >= 0) {
          score += 10;
        } else if (find(d.text, words[i], whole) >= 0) {
          score += 1;
        } else {
          return;
        }
      }
      found.push({ doc: d.doc, score: score, order: order });
    });
    return found.sort(function (a, b) { return b.score - a.score || a.order - b.order; });
  }

  // line is the first line of the document's text that holds one of the words, cut
  // around it.
  function line(text, words) {
    var lines = (text || "").split("\n");
    for (var w = 0; w < words.length; w++) {
      for (var i = 0; i < lines.length; i++) {
        var at = find(fold(lines[i]), words[w], w < words.length - 1);
        if (at >= 0) {
          var from = Math.max(0, at - around / 2);
          var cut = lines[i].slice(from, from + around);
          return (from > 0 ? "… " : "") + cut + (from + around < lines[i].length ? " …" : "");
        }
      }
    }
    return lines[0] ? lines[0].slice(0, around) : "";
  }

  var label = document.createElement("label");
  label.textContent = say.label;
  var field = document.createElement("input");
  field.type = "search";
  field.id = "search-words";
  field.autocomplete = "off";
  label.htmlFor = field.id;
  var status = document.createElement("p");
  status.setAttribute("role", "status");
  var list = document.createElement("ol");
  list.className = "entries";
  root.textContent = ""; // what it says to a reader without scripts
  [label, field, status, list].forEach(function (e) { root.appendChild(e); });

  function typed() {
    return /^#q=/.test(location.hash) ? decode(location.hash.slice(3)) : "";
  }

  function decode(s) {
    try {
      return decodeURIComponent(s.replace(/\+/g, " "));
    } catch (e) {
      return "";
    }
  }

  var rest = ""; // of what the site has and the index does not
  var index = null; // the promise of the documents, folded for the search

  function documents() {
    if (!index) {
      index = fetch(say.index, { credentials: "omit" }).then(function (r) {
        if (!r.ok) {
          throw new Error(r.status);
        }
        return r.json();
      }).then(function (x) {
        // What is not looked through is said, or "no document" would be untrue.
        rest = x.left && say.left ? " " + say.left.replace("%1", x.left) : "";
        if (say.cut && x.docs.some(function (d) { return d.cut; })) {
          rest += " " + say.cut;
        }
        return x.docs.map(function (d) {
          return { doc: d, title: fold(d.title), headings: fold((d.headings || []).join("\n")), text: fold(d.text || "") };
        });
      });
      index.catch(function () { index = null; }); // the next word asks again
    }
    return index;
  }

  function show(found, words) {
    list.textContent = "";
    found.slice(0, most).forEach(function (f) {
      var item = document.createElement("li");
      item.className = "entry";
      var a = document.createElement("a");
      a.href = "/" + f.doc.path.split("/").map(encodeURIComponent).join("/") + "/";
      a.textContent = f.doc.title;
      var p = document.createElement("p");
      p.textContent = line(f.doc.text, words);
      item.appendChild(a);
      item.appendChild(p);
      list.appendChild(item);
    });
    status.textContent = (found.length === 0 ? say.none : say.found.replace("%1", Math.min(found.length, most)).replace("%2", found.length)) + rest;
  }

  var asked = 0;

  function search() {
    var mine = ++asked;
    var words = fold(field.value).split(/\s+/).filter(Boolean).slice(0, 16);
    if (words.length === 0) {
      list.textContent = "";
      status.textContent = "";
      return;
    }
    documents().then(function (docs) {
      if (mine === asked) {
        show(look(docs, words), words);
      }
    }, function () {
      if (mine === asked) {
        list.textContent = "";
        status.textContent = say.failed;
      }
    });
  }

  var wait = 0;
  field.addEventListener("input", function () {
    clearTimeout(wait);
    wait = setTimeout(function () {
      history.replaceState(null, "", field.value.trim() ? "#q=" + encodeURIComponent(field.value.trim()) : location.pathname);
      search();
    }, 120);
  });
  addEventListener("hashchange", function () {
    field.value = typed();
    search();
  });

  field.value = typed();
  search();
  field.focus();
})();
