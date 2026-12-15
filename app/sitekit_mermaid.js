// AutoPanel's site kit: this draws a page's Mermaid diagrams, after the
// vendored mermaid.js has run. The page's policy allows the two scripts by
// their digests and no other, and allows styles from the site's own files
// alone (style-src 'self').
//
// Mermaid styles what it draws in ways that policy refuses: a style element
// in each diagram, a style attribute on many of its elements, and markup
// that carries both. It also measures its text with those styles in force,
// so putting them back afterwards leaves labels cut and misplaced. While
// Mermaid draws, the ways it writes a style therefore go through the CSS
// object model, which the policy allows:
//
//   - a diagram's style element is not inserted: its rules become a
//     constructed stylesheet, and only the rules scoped to that diagram's
//     own id are kept;
//   - a style attribute becomes the element's own declarations;
//   - markup read back, parsed or inserted carries both under other names,
//     so no parser meets a style to refuse, and they are put back once the
//     markup is in the page.
//
// Nothing of the policy changes and nothing is refused. A diagram's box
// contains its layout and its paint, so a label styled to leave it cannot.
// When Mermaid has drawn, every changed method is as it was.
//
// Decision: docs/decisions/site.md#a-diagram-is-drawn-under-the-pages-own-policy
(function () {
  "use strict";

  var data = document.documentElement.dataset;
  var size = { useMaxWidth: !data.diagram };
  var config = { startOnLoad: false, securityLevel: "strict", theme: data.mermaid || "default" };
  ["flowchart", "sequence", "gantt", "journey", "timeline", "class", "state", "er", "pie", "quadrantChart",
    "xyChart", "requirement", "mindmap", "gitGraph", "c4", "sankey", "packet", "block", "architecture", "radar",
    "kanban"].forEach(function (kind) { config[kind] = size; });

  var E = Element.prototype;
  var N = Node.prototype;
  var P = typeof DOMParser === "function" ? DOMParser.prototype : null;
  var setAttribute = E.setAttribute;
  var insertBefore = N.insertBefore;
  var appendChild = N.appendChild;
  var parseFromString = P && P.parseFromString;
  var html = Object.getOwnPropertyDescriptor(E, "innerHTML");
  var late = []; // style elements that had no text yet when they were inserted

  // scoped: every selector of the list begins with the diagram's own id.
  function scoped(selectors, id) {
    return selectors.split(",").every(function (selector) {
      selector = selector.trim();
      return selector === id || [" ", ".", ":", ">", "["].some(function (next) { return selector.indexOf(id + next) === 0; });
    });
  }

  // adopt keeps a diagram's rules: those scoped to its id, and its keyframes.
  function adopt(css, id) {
    if (!css || !id) {
      return;
    }
    try {
      var sheet = new CSSStyleSheet();
      sheet.replaceSync(css);
      for (var i = sheet.cssRules.length - 1; i >= 0; i--) {
        var rule = sheet.cssRules[i];
        if (!(rule.type === 7 || (rule.type === 1 && scoped(rule.selectorText, "#" + id)))) {
          sheet.deleteRule(i);
        }
      }
      document.adoptedStyleSheets = document.adoptedStyleSheets.concat([sheet]);
    } catch (e) {
      // a browser without constructed stylesheets: the diagram keeps Mermaid's shapes, unstyled
    }
  }

  function isStyle(node) {
    return !!node && node.nodeType === 1 && node.localName === "style";
  }

  // take is a style element on its way into parent: it is kept out, and its rules adopted.
  function take(parent, node) {
    var svg = parent.closest ? parent.closest("svg") : null;
    var id = svg ? svg.id : "";
    if (node.textContent) {
      adopt(node.textContent, id);
    } else {
      late.push([node, id]);
    }
    return node;
  }

  // text is what the HTML parser reads as text after each of these tags, up
  // to the tag that closes it: nothing in there is a tag, whatever it looks
  // like. plaintext has no end.
  var text = {};
  ["textarea", "title", "xmp", "iframe", "noembed", "noframes", "noscript", "script"].forEach(function (name) {
    text[name] = new RegExp("</" + name + "(?=[\\t\\n\\f\\r />]|$)", "i");
  });

  // scriptEnd gives where a script's text ends: at the closing tag the parser
  // takes for it, or at the markup's end. After "<!--" a second "<script" may
  // open and close inside the first without ending it; "-->" ends that part.
  function scriptEnd(markup, i) {
    var n = markup.length;
    var edge = /[\t\n\f\r \/>]/;
    var depth = 0; // 0: a script's text; 1: after "<!--"; 2: in a second script after it
    while (i < n) {
      if (depth === 0 && markup.substr(i, 4) === "<!--") {
        depth = 1;
        i += 2; // on its dashes: "<!-->" ends the part at once
        continue;
      }
      if (depth !== 0 && markup.substr(i, 3) === "-->") {
        depth = 0;
        i += 3;
        continue;
      }
      if (markup.charAt(i) === "<") {
        var closes = markup.charAt(i + 1) === "/";
        var at = i + (closes ? 2 : 1);
        if (markup.substr(at, 6).toLowerCase() === "script" && (at + 6 >= n || edge.test(markup.charAt(at + 6)))) {
          if (closes && depth !== 2) {
            return i;
          }
          if (closes || depth === 1) {
            depth = closes ? 1 : 2;
            i = at + 6;
            continue;
          }
        }
      }
      i++;
    }
    return n;
  }

  // rename gives the attribute style and the element style other names, in
  // tags alone. It reads markup as the HTML parser does, so that it names
  // the attributes the parser will and nothing else:
  //   - in a tag, a name may follow a space, a solidus or a closing quote,
  //     may have spaces around its "=", and a value with no quotes ends at a
  //     space;
  //   - what an attribute's value holds is left as it is;
  //   - so is what the parser reads as text: what a textarea, a title and
  //     the like hold, a script to the closing tag the parser takes for it,
  //     a comment to its "-->", a CDATA section to its "]]>";
  //   - and what the parser makes a comment of: "<?" and "</" before what
  //     is no letter, each to the first ">".
  // Where the parser and this differ, this errs to leaving the markup alone:
  // the parser reads a title or a script inside an svg as markup, what a
  // noscript holds as markup when scripting is off (as it is in a parser's
  // own document), and a CDATA section outside an svg as a comment. A style
  // it left is refused by the page's policy, as every style was before; an
  // author's text is never changed.
  // What a style element holds is read on: the element is renamed, so the
  // parser will read what it holds as markup too.
  function rename(markup) {
    if (!/style/i.test(markup)) {
      return markup;
    }
    var space = /[\t\n\f\r ]/;
    var out = "";
    var i = 0;
    var n = markup.length;
    while (i < n) {
      var ch = markup.charAt(i);
      var next = markup.charAt(i + 1);
      if (ch !== "<" || !/[A-Za-z\/!?]/.test(next)) {
        out += ch; // text
        i++;
        continue;
      }
      var from = i;
      if (next === "!" || next === "?" || (next === "/" && !/[A-Za-z]/.test(markup.charAt(i + 2)))) {
        // A comment, a CDATA section, a declaration, or what the parser makes
        // a comment of: as it is, to its end.
        var end;
        if (markup.substr(i, 4) === "<!--") {
          end = /--!?>/.exec(markup.slice(i + 2)); // from its dashes: "<!-->" is a whole comment
          end = end ? i + 2 + end.index + end[0].length : n;
        } else if (markup.substr(i, 9) === "<![CDATA[") {
          end = markup.indexOf("]]>", i + 9);
          end = end < 0 ? n : end + 3;
        } else {
          end = markup.indexOf(">", i);
          end = end < 0 ? n : end + 1;
        }
        out += markup.slice(from, end);
        i = end;
        continue;
      }
      // The tag's name.
      var opens = markup.charAt(i + 1) !== "/";
      i += opens ? 1 : 2;
      out += markup.slice(from, i);
      from = i;
      while (i < n && !space.test(markup.charAt(i)) && !/[\/>]/.test(markup.charAt(i))) {
        i++;
      }
      var name = markup.slice(from, i);
      var tag = name.toLowerCase();
      out += tag === "style" ? "ap-style" : name;
      // Its attributes, to the tag's end.
      while (i < n) {
        from = i;
        while (i < n && (space.test(markup.charAt(i)) || markup.charAt(i) === "/")) {
          i++;
        }
        out += markup.slice(from, i);
        if (i >= n) {
          break;
        }
        if (markup.charAt(i) === ">") {
          out += ">";
          i++;
          break;
        }
        from = i;
        i++; // a name's first character, whatever it is
        while (i < n && !space.test(markup.charAt(i)) && !/[\/>=]/.test(markup.charAt(i))) {
          i++;
        }
        name = markup.slice(from, i);
        out += name.toLowerCase() === "style" ? "data-ap-style" : name;
        from = i;
        while (i < n && space.test(markup.charAt(i))) {
          i++;
        }
        if (markup.charAt(i) === "=") {
          i++;
          while (i < n && space.test(markup.charAt(i))) {
            i++;
          }
          var quote = markup.charAt(i);
          if (quote === '"' || quote === "'") {
            i = markup.indexOf(quote, i + 1);
            i = i < 0 ? n : i + 1;
          } else {
            while (i < n && !space.test(markup.charAt(i)) && markup.charAt(i) !== ">") {
              i++;
            }
          }
        }
        out += markup.slice(from, i);
      }
      // What the parser reads as text after this tag goes as it is.
      if (opens && (tag === "plaintext" || text.hasOwnProperty(tag))) {
        from = i;
        if (tag === "script") {
          i = scriptEnd(markup, i);
        } else {
          var close = tag === "plaintext" ? null : text[tag].exec(markup.slice(i));
          i = close ? i + close.index : n;
        }
        out += markup.slice(from, i);
      }
    }
    return out;
  }

  // restyle puts back what rename took out of markup now in the page.
  function restyle(root) {
    var named = root.querySelectorAll("[data-ap-style]");
    var i;
    for (i = 0; i < named.length; i++) {
      var css = named[i].getAttribute("data-ap-style");
      named[i].removeAttribute("data-ap-style");
      if (named[i].style) {
        named[i].style.cssText = css;
      }
    }
    var styles = root.querySelectorAll("ap-style");
    for (i = 0; i < styles.length; i++) {
      styles[i].parentNode.removeChild(styles[i]); // a style element in markup is not Mermaid's own
    }
  }

  function intercept() {
    E.setAttribute = function (name, value) {
      if (name === "style" && this.style) {
        this.style.cssText = value;
        return undefined;
      }
      return setAttribute.call(this, name, value);
    };
    N.insertBefore = function (node, before) {
      return isStyle(node) ? take(this, node) : insertBefore.call(this, node, before);
    };
    N.appendChild = function (node) {
      return isStyle(node) ? take(this, node) : appendChild.call(this, node);
    };
    if (parseFromString) {
      P.parseFromString = function (markup, type) {
        return parseFromString.call(this, rename(String(markup)), type);
      };
    }
    Object.defineProperty(E, "innerHTML", {
      configurable: true,
      enumerable: html.enumerable,
      get: function () { return rename(html.get.call(this)); },
      set: function (markup) {
        html.set.call(this, rename(String(markup)));
        restyle(this);
      }
    });
  }

  function restore() {
    E.setAttribute = setAttribute;
    N.insertBefore = insertBefore;
    N.appendChild = appendChild;
    if (parseFromString) {
      P.parseFromString = parseFromString;
    }
    Object.defineProperty(E, "innerHTML", html);
    late.forEach(function (entry) { adopt(entry[0].textContent, entry[1]); });
    late = [];
  }

  mermaid.initialize(config);
  Array.prototype.forEach.call(document.querySelectorAll("pre.mermaid"), function (pre) {
    if (pre.style) {
      pre.style.contain = "layout paint";
    }
  });
  var able = typeof CSSStyleSheet === "function" && !!html && !!html.get && !!html.set && html.configurable;
  if (able) {
    intercept();
  }
  var drawn = mermaid.run({ querySelector: "pre.mermaid", suppressErrors: true });
  if (able) {
    drawn.then(restore, restore);
  }
})();
