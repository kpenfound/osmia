// src/styles/tokens.css?inline
var e = globalThis, t = e.ShadowRoot && (e.ShadyCSS === void 0 || e.ShadyCSS.nativeShadow) && "adoptedStyleSheets" in Document.prototype && "replace" in CSSStyleSheet.prototype, n = Symbol(), r = /* @__PURE__ */ new WeakMap(), i = class {
	constructor(e, t, r) {
		if (this._$cssResult$ = !0, r !== n) throw Error("CSSResult is not constructable. Use `unsafeCSS` or `css` instead.");
		this.cssText = e, this.t = t;
	}
	get styleSheet() {
		let e = this.o, n = this.t;
		if (t && e === void 0) {
			let t = n !== void 0 && n.length === 1;
			t && (e = r.get(n)), e === void 0 && ((this.o = e = new CSSStyleSheet()).replaceSync(this.cssText), t && r.set(n, e));
		}
		return e;
	}
	toString() {
		return this.cssText;
	}
}, a = (e) => new i(typeof e == "string" ? e : e + "", void 0, n), o = (e, ...t) => new i(e.length === 1 ? e[0] : t.reduce((t, n, r) => t + ((e) => {
	if (!0 === e._$cssResult$) return e.cssText;
	if (typeof e == "number") return e;
	throw Error("Value passed to 'css' function must be a 'css' function result: " + e + ". Use 'unsafeCSS' to pass non-literal values, but take care to ensure page security.");
})(n) + e[r + 1], e[0]), e, n), s = (n, r) => {
	if (t) n.adoptedStyleSheets = r.map((e) => e instanceof CSSStyleSheet ? e : e.styleSheet);
	else for (let t of r) {
		let r = document.createElement("style"), i = e.litNonce;
		i !== void 0 && r.setAttribute("nonce", i), r.textContent = t.cssText, n.appendChild(r);
	}
}, c = t ? (e) => e : (e) => e instanceof CSSStyleSheet ? ((e) => {
	let t = "";
	for (let n of e.cssRules) t += n.cssText;
	return a(t);
})(e) : e, { is: l, defineProperty: u, getOwnPropertyDescriptor: d, getOwnPropertyNames: ee, getOwnPropertySymbols: te, getPrototypeOf: ne } = Object, f = globalThis, re = f.trustedTypes, ie = re ? re.emptyScript : "", ae = f.reactiveElementPolyfillSupport, p = (e, t) => e, m = {
	toAttribute(e, t) {
		switch (t) {
			case Boolean:
				e = e ? ie : null;
				break;
			case Object:
			case Array: e = e == null ? e : JSON.stringify(e);
		}
		return e;
	},
	fromAttribute(e, t) {
		let n = e;
		switch (t) {
			case Boolean:
				n = e !== null;
				break;
			case Number:
				n = e === null ? null : Number(e);
				break;
			case Object:
			case Array: try {
				n = JSON.parse(e);
			} catch {
				n = null;
			}
		}
		return n;
	}
}, oe = (e, t) => !l(e, t), h = {
	attribute: !0,
	type: String,
	converter: m,
	reflect: !1,
	useDefault: !1,
	hasChanged: oe
};
Symbol.metadata ??= Symbol("metadata"), f.litPropertyMetadata ??= /* @__PURE__ */ new WeakMap();
var g = class extends HTMLElement {
	static addInitializer(e) {
		this._$Ei(), (this.l ??= []).push(e);
	}
	static get observedAttributes() {
		return this.finalize(), this._$Eh && [...this._$Eh.keys()];
	}
	static createProperty(e, t = h) {
		if (t.state && (t.attribute = !1), this._$Ei(), this.prototype.hasOwnProperty(e) && ((t = Object.create(t)).wrapped = !0), this.elementProperties.set(e, t), !t.noAccessor) {
			let n = Symbol(), r = this.getPropertyDescriptor(e, n, t);
			r !== void 0 && u(this.prototype, e, r);
		}
	}
	static getPropertyDescriptor(e, t, n) {
		let { get: r, set: i } = d(this.prototype, e) ?? {
			get() {
				return this[t];
			},
			set(e) {
				this[t] = e;
			}
		};
		return {
			get: r,
			set(t) {
				let a = r?.call(this);
				i?.call(this, t), this.requestUpdate(e, a, n);
			},
			configurable: !0,
			enumerable: !0
		};
	}
	static getPropertyOptions(e) {
		return this.elementProperties.get(e) ?? h;
	}
	static _$Ei() {
		if (this.hasOwnProperty(p("elementProperties"))) return;
		let e = ne(this);
		e.finalize(), e.l !== void 0 && (this.l = [...e.l]), this.elementProperties = new Map(e.elementProperties);
	}
	static finalize() {
		if (this.hasOwnProperty(p("finalized"))) return;
		if (this.finalized = !0, this._$Ei(), this.hasOwnProperty(p("properties"))) {
			let e = this.properties, t = [...ee(e), ...te(e)];
			for (let n of t) this.createProperty(n, e[n]);
		}
		let e = this[Symbol.metadata];
		if (e !== null) {
			let t = litPropertyMetadata.get(e);
			if (t !== void 0) for (let [e, n] of t) this.elementProperties.set(e, n);
		}
		this._$Eh = /* @__PURE__ */ new Map();
		for (let [e, t] of this.elementProperties) {
			let n = this._$Eu(e, t);
			n !== void 0 && this._$Eh.set(n, e);
		}
		this.elementStyles = this.finalizeStyles(this.styles);
	}
	static finalizeStyles(e) {
		let t = [];
		if (Array.isArray(e)) {
			let n = new Set(e.flat(1 / 0).reverse());
			for (let e of n) t.unshift(c(e));
		} else e !== void 0 && t.push(c(e));
		return t;
	}
	static _$Eu(e, t) {
		let n = t.attribute;
		return !1 === n ? void 0 : typeof n == "string" ? n : typeof e == "string" ? e.toLowerCase() : void 0;
	}
	constructor() {
		super(), this._$Ep = void 0, this.isUpdatePending = !1, this.hasUpdated = !1, this._$Em = null, this._$Ev();
	}
	_$Ev() {
		this._$ES = new Promise((e) => this.enableUpdating = e), this._$AL = /* @__PURE__ */ new Map(), this._$E_(), this.requestUpdate(), this.constructor.l?.forEach((e) => e(this));
	}
	addController(e) {
		(this._$EO ??= /* @__PURE__ */ new Set()).add(e), this.renderRoot !== void 0 && this.isConnected && e.hostConnected?.();
	}
	removeController(e) {
		this._$EO?.delete(e);
	}
	_$E_() {
		let e = /* @__PURE__ */ new Map(), t = this.constructor.elementProperties;
		for (let n of t.keys()) this.hasOwnProperty(n) && (e.set(n, this[n]), delete this[n]);
		e.size > 0 && (this._$Ep = e);
	}
	createRenderRoot() {
		let e = this.shadowRoot ?? this.attachShadow(this.constructor.shadowRootOptions);
		return s(e, this.constructor.elementStyles), e;
	}
	connectedCallback() {
		this.renderRoot ??= this.createRenderRoot(), this.enableUpdating(!0), this._$EO?.forEach((e) => e.hostConnected?.());
	}
	enableUpdating(e) {}
	disconnectedCallback() {
		this._$EO?.forEach((e) => e.hostDisconnected?.());
	}
	attributeChangedCallback(e, t, n) {
		this._$AK(e, n);
	}
	_$ET(e, t) {
		let n = this.constructor.elementProperties.get(e), r = this.constructor._$Eu(e, n);
		if (r !== void 0 && !0 === n.reflect) {
			let i = (n.converter?.toAttribute === void 0 ? m : n.converter).toAttribute(t, n.type);
			this._$Em = e, i == null ? this.removeAttribute(r) : this.setAttribute(r, i), this._$Em = null;
		}
	}
	_$AK(e, t) {
		let n = this.constructor, r = n._$Eh.get(e);
		if (r !== void 0 && this._$Em !== r) {
			let e = n.getPropertyOptions(r), i = typeof e.converter == "function" ? { fromAttribute: e.converter } : e.converter?.fromAttribute === void 0 ? m : e.converter;
			this._$Em = r;
			let a = i.fromAttribute(t, e.type);
			this[r] = a ?? this._$Ej?.get(r) ?? a, this._$Em = null;
		}
	}
	requestUpdate(e, t, n, r = !1, i) {
		if (e !== void 0) {
			let a = this.constructor;
			if (!1 === r && (i = this[e]), n ??= a.getPropertyOptions(e), !((n.hasChanged ?? oe)(i, t) || n.useDefault && n.reflect && i === this._$Ej?.get(e) && !this.hasAttribute(a._$Eu(e, n)))) return;
			this.C(e, t, n);
		}
		!1 === this.isUpdatePending && (this._$ES = this._$EP());
	}
	C(e, t, { useDefault: n, reflect: r, wrapped: i }, a) {
		n && !(this._$Ej ??= /* @__PURE__ */ new Map()).has(e) && (this._$Ej.set(e, a ?? t ?? this[e]), !0 !== i || a !== void 0) || (this._$AL.has(e) || (this.hasUpdated || n || (t = void 0), this._$AL.set(e, t)), !0 === r && this._$Em !== e && (this._$Eq ??= /* @__PURE__ */ new Set()).add(e));
	}
	async _$EP() {
		this.isUpdatePending = !0;
		try {
			await this._$ES;
		} catch (e) {
			Promise.reject(e);
		}
		let e = this.scheduleUpdate();
		return e != null && await e, !this.isUpdatePending;
	}
	scheduleUpdate() {
		return this.performUpdate();
	}
	performUpdate() {
		if (!this.isUpdatePending) return;
		if (!this.hasUpdated) {
			if (this.renderRoot ??= this.createRenderRoot(), this._$Ep) {
				for (let [e, t] of this._$Ep) this[e] = t;
				this._$Ep = void 0;
			}
			let e = this.constructor.elementProperties;
			if (e.size > 0) for (let [t, n] of e) {
				let { wrapped: e } = n, r = this[t];
				!0 !== e || this._$AL.has(t) || r === void 0 || this.C(t, void 0, n, r);
			}
		}
		let e = !1, t = this._$AL;
		try {
			e = this.shouldUpdate(t), e ? (this.willUpdate(t), this._$EO?.forEach((e) => e.hostUpdate?.()), this.update(t)) : this._$EM();
		} catch (t) {
			throw e = !1, this._$EM(), t;
		}
		e && this._$AE(t);
	}
	willUpdate(e) {}
	_$AE(e) {
		this._$EO?.forEach((e) => e.hostUpdated?.()), this.hasUpdated || (this.hasUpdated = !0, this.firstUpdated(e)), this.updated(e);
	}
	_$EM() {
		this._$AL = /* @__PURE__ */ new Map(), this.isUpdatePending = !1;
	}
	get updateComplete() {
		return this.getUpdateComplete();
	}
	getUpdateComplete() {
		return this._$ES;
	}
	shouldUpdate(e) {
		return !0;
	}
	update(e) {
		this._$Eq &&= this._$Eq.forEach((e) => this._$ET(e, this[e])), this._$EM();
	}
	updated(e) {}
	firstUpdated(e) {}
};
g.elementStyles = [], g.shadowRootOptions = { mode: "open" }, g[p("elementProperties")] = /* @__PURE__ */ new Map(), g[p("finalized")] = /* @__PURE__ */ new Map(), ae?.({ ReactiveElement: g }), (f.reactiveElementVersions ??= []).push("2.1.2");
// node_modules/.pnpm/lit-html@3.3.3/node_modules/lit-html/lit-html.js
var _ = globalThis, se = (e) => e, v = _.trustedTypes, ce = v ? v.createPolicy("lit-html", { createHTML: (e) => e }) : void 0, y = "$lit$", b = `lit$${Math.random().toFixed(9).slice(2)}$`, x = "?" + b, le = `<${x}>`, S = document, C = () => S.createComment(""), w = (e) => e === null || typeof e != "object" && typeof e != "function", T = Array.isArray, ue = (e) => T(e) || typeof e?.[Symbol.iterator] == "function", E = "[ 	\n\f\r]", D = /<(?:(!--|\/[^a-zA-Z])|(\/?[a-zA-Z][^>\s]*)|(\/?$))/g, de = /-->/g, fe = />/g, O = RegExp(`>|${E}(?:([^\\s"'>=/]+)(${E}*=${E}*(?:[^ \t\n\f\r"'\`<>=]|("|')|))|$)`, "g"), pe = /'/g, me = /"/g, he = /^(?:script|style|textarea|title)$/i, ge = (e) => (t, ...n) => ({
	_$litType$: e,
	strings: t,
	values: n
}), k = ge(1), A = ge(2), j = Symbol.for("lit-noChange"), M = Symbol.for("lit-nothing"), _e = /* @__PURE__ */ new WeakMap(), N = S.createTreeWalker(S, 129);
function P(e, t) {
	if (!T(e) || !e.hasOwnProperty("raw")) throw Error("invalid template strings array");
	return ce === void 0 ? t : ce.createHTML(t);
}
var F = (e, t) => {
	let n = e.length - 1, r = [], i, a = t === 2 ? "<svg>" : t === 3 ? "<math>" : "", o = D;
	for (let t = 0; t < n; t++) {
		let n = e[t], s, c, l = -1, u = 0;
		for (; u < n.length && (o.lastIndex = u, c = o.exec(n), c !== null);) u = o.lastIndex, o === D ? c[1] === "!--" ? o = de : c[1] === void 0 ? c[2] === void 0 ? c[3] !== void 0 && (o = O) : (he.test(c[2]) && (i = RegExp("</" + c[2], "g")), o = O) : o = fe : o === O ? c[0] === ">" ? (o = i ?? D, l = -1) : c[1] === void 0 ? l = -2 : (l = o.lastIndex - c[2].length, s = c[1], o = c[3] === void 0 ? O : c[3] === "\"" ? me : pe) : o === me || o === pe ? o = O : o === de || o === fe ? o = D : (o = O, i = void 0);
		let d = o === O && e[t + 1].startsWith("/>") ? " " : "";
		a += o === D ? n + le : l >= 0 ? (r.push(s), n.slice(0, l) + y + n.slice(l) + b + d) : n + b + (l === -2 ? t : d);
	}
	return [P(e, a + (e[n] || "<?>") + (t === 2 ? "</svg>" : t === 3 ? "</math>" : "")), r];
}, I = class e {
	constructor({ strings: t, _$litType$: n }, r) {
		let i;
		this.parts = [];
		let a = 0, o = 0, s = t.length - 1, c = this.parts, [l, u] = F(t, n);
		if (this.el = e.createElement(l, r), N.currentNode = this.el.content, n === 2 || n === 3) {
			let e = this.el.content.firstChild;
			e.replaceWith(...e.childNodes);
		}
		for (; (i = N.nextNode()) !== null && c.length < s;) {
			if (i.nodeType === 1) {
				if (i.hasAttributes()) for (let e of i.getAttributeNames()) if (e.endsWith(y)) {
					let t = u[o++], n = i.getAttribute(e).split(b), r = /([.?@])?(.*)/.exec(t);
					c.push({
						type: 1,
						index: a,
						name: r[2],
						strings: n,
						ctor: r[1] === "." ? ye : r[1] === "?" ? be : r[1] === "@" ? xe : z
					}), i.removeAttribute(e);
				} else e.startsWith(b) && (c.push({
					type: 6,
					index: a
				}), i.removeAttribute(e));
				if (he.test(i.tagName)) {
					let e = i.textContent.split(b), t = e.length - 1;
					if (t > 0) {
						i.textContent = v ? v.emptyScript : "";
						for (let n = 0; n < t; n++) i.append(e[n], C()), N.nextNode(), c.push({
							type: 2,
							index: ++a
						});
						i.append(e[t], C());
					}
				}
			} else if (i.nodeType === 8) {
				if (i.data === x) c.push({
					type: 2,
					index: a
				});
				else {
					let e = -1;
					for (; (e = i.data.indexOf(b, e + 1)) !== -1;) c.push({
						type: 7,
						index: a
					}), e += b.length - 1;
				}
			}
			a++;
		}
	}
	static createElement(e, t) {
		let n = S.createElement("template");
		return n.innerHTML = e, n;
	}
};
function L(e, t, n = e, r) {
	if (t === j) return t;
	let i = r === void 0 ? n._$Cl : n._$Co?.[r], a = w(t) ? void 0 : t._$litDirective$;
	return i?.constructor !== a && (i?._$AO?.(!1), a === void 0 ? i = void 0 : (i = new a(e), i._$AT(e, n, r)), r === void 0 ? n._$Cl = i : (n._$Co ??= [])[r] = i), i !== void 0 && (t = L(e, i._$AS(e, t.values), i, r)), t;
}
var ve = class {
	constructor(e, t) {
		this._$AV = [], this._$AN = void 0, this._$AD = e, this._$AM = t;
	}
	get parentNode() {
		return this._$AM.parentNode;
	}
	get _$AU() {
		return this._$AM._$AU;
	}
	u(e) {
		let { el: { content: t }, parts: n } = this._$AD, r = (e?.creationScope ?? S).importNode(t, !0);
		N.currentNode = r;
		let i = N.nextNode(), a = 0, o = 0, s = n[0];
		for (; s !== void 0;) {
			if (a === s.index) {
				let t;
				s.type === 2 ? t = new R(i, i.nextSibling, this, e) : s.type === 1 ? t = new s.ctor(i, s.name, s.strings, this, e) : s.type === 6 && (t = new Se(i, this, e)), this._$AV.push(t), s = n[++o];
			}
			a !== s?.index && (i = N.nextNode(), a++);
		}
		return N.currentNode = S, r;
	}
	p(e) {
		let t = 0;
		for (let n of this._$AV) n !== void 0 && (n.strings === void 0 ? n._$AI(e[t]) : (n._$AI(e, n, t), t += n.strings.length - 2)), t++;
	}
}, R = class e {
	get _$AU() {
		return this._$AM?._$AU ?? this._$Cv;
	}
	constructor(e, t, n, r) {
		this.type = 2, this._$AH = M, this._$AN = void 0, this._$AA = e, this._$AB = t, this._$AM = n, this.options = r, this._$Cv = r?.isConnected ?? !0;
	}
	get parentNode() {
		let e = this._$AA.parentNode, t = this._$AM;
		return t !== void 0 && e?.nodeType === 11 && (e = t.parentNode), e;
	}
	get startNode() {
		return this._$AA;
	}
	get endNode() {
		return this._$AB;
	}
	_$AI(e, t = this) {
		e = L(this, e, t), w(e) ? e === M || e == null || e === "" ? (this._$AH !== M && this._$AR(), this._$AH = M) : e !== this._$AH && e !== j && this._(e) : e._$litType$ === void 0 ? e.nodeType === void 0 ? ue(e) ? this.k(e) : this._(e) : this.T(e) : this.$(e);
	}
	O(e) {
		return this._$AA.parentNode.insertBefore(e, this._$AB);
	}
	T(e) {
		this._$AH !== e && (this._$AR(), this._$AH = this.O(e));
	}
	_(e) {
		this._$AH !== M && w(this._$AH) ? this._$AA.nextSibling.data = e : this.T(S.createTextNode(e)), this._$AH = e;
	}
	$(e) {
		let { values: t, _$litType$: n } = e, r = typeof n == "number" ? this._$AC(e) : (n.el === void 0 && (n.el = I.createElement(P(n.h, n.h[0]), this.options)), n);
		if (this._$AH?._$AD === r) this._$AH.p(t);
		else {
			let e = new ve(r, this), n = e.u(this.options);
			e.p(t), this.T(n), this._$AH = e;
		}
	}
	_$AC(e) {
		let t = _e.get(e.strings);
		return t === void 0 && _e.set(e.strings, t = new I(e)), t;
	}
	k(t) {
		T(this._$AH) || (this._$AH = [], this._$AR());
		let n = this._$AH, r, i = 0;
		for (let a of t) i === n.length ? n.push(r = new e(this.O(C()), this.O(C()), this, this.options)) : r = n[i], r._$AI(a), i++;
		i < n.length && (this._$AR(r && r._$AB.nextSibling, i), n.length = i);
	}
	_$AR(e = this._$AA.nextSibling, t) {
		for (this._$AP?.(!1, !0, t); e !== this._$AB;) {
			let t = se(e).nextSibling;
			se(e).remove(), e = t;
		}
	}
	setConnected(e) {
		this._$AM === void 0 && (this._$Cv = e, this._$AP?.(e));
	}
}, z = class {
	get tagName() {
		return this.element.tagName;
	}
	get _$AU() {
		return this._$AM._$AU;
	}
	constructor(e, t, n, r, i) {
		this.type = 1, this._$AH = M, this._$AN = void 0, this.element = e, this.name = t, this._$AM = r, this.options = i, n.length > 2 || n[0] !== "" || n[1] !== "" ? (this._$AH = Array(n.length - 1).fill(/* @__PURE__ */ new String()), this.strings = n) : this._$AH = M;
	}
	_$AI(e, t = this, n, r) {
		let i = this.strings, a = !1;
		if (i === void 0) e = L(this, e, t, 0), a = !w(e) || e !== this._$AH && e !== j, a && (this._$AH = e);
		else {
			let r = e, o, s;
			for (e = i[0], o = 0; o < i.length - 1; o++) s = L(this, r[n + o], t, o), s === j && (s = this._$AH[o]), a ||= !w(s) || s !== this._$AH[o], s === M ? e = M : e !== M && (e += (s ?? "") + i[o + 1]), this._$AH[o] = s;
		}
		a && !r && this.j(e);
	}
	j(e) {
		e === M ? this.element.removeAttribute(this.name) : this.element.setAttribute(this.name, e ?? "");
	}
}, ye = class extends z {
	constructor() {
		super(...arguments), this.type = 3;
	}
	j(e) {
		this.element[this.name] = e === M ? void 0 : e;
	}
}, be = class extends z {
	constructor() {
		super(...arguments), this.type = 4;
	}
	j(e) {
		this.element.toggleAttribute(this.name, !!e && e !== M);
	}
}, xe = class extends z {
	constructor(e, t, n, r, i) {
		super(e, t, n, r, i), this.type = 5;
	}
	_$AI(e, t = this) {
		if ((e = L(this, e, t, 0) ?? M) === j) return;
		let n = this._$AH, r = e === M && n !== M || e.capture !== n.capture || e.once !== n.once || e.passive !== n.passive, i = e !== M && (n === M || r);
		r && this.element.removeEventListener(this.name, this, n), i && this.element.addEventListener(this.name, this, e), this._$AH = e;
	}
	handleEvent(e) {
		typeof this._$AH == "function" ? this._$AH.call(this.options?.host ?? this.element, e) : this._$AH.handleEvent(e);
	}
}, Se = class {
	constructor(e, t, n) {
		this.element = e, this.type = 6, this._$AN = void 0, this._$AM = t, this.options = n;
	}
	get _$AU() {
		return this._$AM._$AU;
	}
	_$AI(e) {
		L(this, e);
	}
}, Ce = {
	M: y,
	P: b,
	A: x,
	C: 1,
	L: F,
	R: ve,
	D: ue,
	V: L,
	I: R,
	H: z,
	N: be,
	U: xe,
	B: ye,
	F: Se
};
(0, _.litHtmlPolyfillSupport)?.(I, R), (_.litHtmlVersions ??= []).push("3.3.3");
var we = (e, t, n) => {
	let r = n?.renderBefore ?? t, i = r._$litPart$;
	if (i === void 0) {
		let e = n?.renderBefore ?? null;
		r._$litPart$ = i = new R(t.insertBefore(C(), e), e, void 0, n ?? {});
	}
	return i._$AI(e), i;
}, B = globalThis, V = class extends g {
	constructor() {
		super(...arguments), this.renderOptions = { host: this }, this._$Do = void 0;
	}
	createRenderRoot() {
		let e = super.createRenderRoot();
		return this.renderOptions.renderBefore ??= e.firstChild, e;
	}
	update(e) {
		let t = this.render();
		this.hasUpdated || (this.renderOptions.isConnected = this.isConnected), super.update(e), this._$Do = we(t, this.renderRoot, this.renderOptions);
	}
	connectedCallback() {
		super.connectedCallback(), this._$Do?.setConnected(!0);
	}
	disconnectedCallback() {
		super.disconnectedCallback(), this._$Do?.setConnected(!1);
	}
	render() {
		return j;
	}
};
V._$litElement$ = !0, V.finalized = !0, B.litElementHydrateSupport?.({ LitElement: V }), (0, B.litElementPolyfillSupport)?.({ LitElement: V }), (B.litElementVersions ??= []).push("4.2.2");
// src/icons.ts
var H = (e) => A`
  <svg viewBox="0 0 16 16" width="1em" height="1em" fill="currentColor"
       shape-rendering="crispEdges" aria-hidden="true">${e}</svg>`, U = {
	scrap: H(A`
    <path d="M5 1h6l4 7-4 7H5L1 8z"/>
    <path fill="var(--ftl-surface-sunken, #000)" d="M6 6h4v4H6z"/>`),
	fuel: H(A`
    <path d="M4 2h5l1 1h2v2l1 1v9H3V5z"/>
    <path fill="var(--ftl-surface-sunken, #000)" d="M5 7h6v1H5zM5 10h6v1H5z"/>`),
	missiles: H(A`
    <path d="M7 0h2l1 2v9l2 2v3h-2l-1-2H7l-1 2H4v-3l2-2V2z"/>
    <path fill="var(--ftl-surface-sunken, #000)" d="M7 4h2v2H7z"/>`),
	drones: H(A`
    <path d="M6 5h4v1h1v4h-1v1H6v-1H5V6h1z"/>
    <path d="M1 1h4v2H3v2H1zM11 1h4v4h-2V3h-2zM1 11h2v2h2v2H1zM13 11h2v4h-4v-2h2z"/>`),
	crew: H(A`
    <path d="M6 2h4v1h1v4h-1v1H6V7H5V3h1z"/>
    <path d="M4 9h8v1h1v1h1v4H2v-4h1v-1h1z"/>`),
	check: H(A`<path d="M13 3h2v3h-1v1h-1v1h-1v1h-1v1h-1v1H9v1H8v1H6v-1H5v-1H4V9H3V8H2V6h3v1h1v1h1v1h1V8h1V7h1V6h1V5h1V4h1z"/>`),
	close: H(A`<path d="M2 2h3l3 3 3-3h3v3l-3 3 3 3v3h-3l-3-3-3 3H2v-3l3-3-3-3z"/>`),
	warning: H(A`
    <path d="M7 1h2l7 14H0z"/>
    <path fill="var(--ftl-surface-sunken, #000)" d="M7 5h2v5H7zM7 11h2v2H7z"/>`),
	bolt: H(A`<path d="M9 0h3L9 6h4L5 16l2-7H3z"/>`),
	shield: H(A`<path d="M3 1h10l1 1v6l-2 4-4 3-4-3-2-4V2z"/>`),
	standby: H(A`<path fill-rule="evenodd" d="M5 2h6v1h2v2h1v6h-1v2h-2v1H5v-1H3v-2H2V5h1V3h2zM6 5v1H5v4h1v1h4v-1h1V6h-1V5z"/>`),
	plus: H(A`<path d="M6 2h4v4h4v4h-4v4H6v-4H2V6h4z"/>`),
	grid: H(A`<path d="M2 2h5v5H2zM9 2h5v5H9zM2 9h5v5H2zM9 9h5v5H9z"/>`)
}, W = o`
  :host {
    box-sizing: border-box;
    font-family: var(--ftl-font-body);
    font-size: var(--ftl-text-size);
    color: var(--ftl-text);
    -webkit-font-smoothing: none;
  }
  :host([hidden]) {
    display: none !important;
  }
  *,
  *::before,
  *::after {
    box-sizing: inherit;
  }
  :focus-visible {
    outline: 2px solid var(--ftl-accent);
    outline-offset: 3px;
  }
`, G = o`
  .frame {
    background: var(--ftl-surface);
    border: var(--ftl-border-width) solid var(--ftl-line);
    border-radius: var(--ftl-radius);
    box-shadow:
      0 0 0 2px var(--ftl-outline),
      inset 0 0 0 2px rgb(0 0 0 / 0.45),
      0 6px 18px rgb(0 0 0 / 0.5);
  }
`, K = o`
  .label {
    font-family: var(--ftl-font-display);
    text-transform: uppercase;
    letter-spacing: var(--ftl-label-tracking);
    line-height: 1;
  }
`;
function Te(e) {
	return e > .5 ? "var(--ftl-green)" : e > .25 ? "var(--ftl-yellow)" : "var(--ftl-red)";
}
var q = (e, t, n) => Math.min(n, Math.max(t, e));
function Ee(e, t) {
	return e === "auto" ? Te(t) : `var(--ftl-${e})`;
}
// src/components/alert.ts
var De = class extends V {
	static {
		this.properties = {
			variant: {
				type: String,
				reflect: !0
			},
			heading: { type: String },
			blink: {
				type: Boolean,
				reflect: !0
			},
			banner: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this.variant = "info", this.heading = "", this.blink = !1, this.banner = !1;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: block;
        --_c: var(--ftl-blue);
      }
      :host([variant='success']) {
        --_c: var(--ftl-green);
      }
      :host([variant='warning']) {
        --_c: var(--ftl-yellow);
      }
      :host([variant='danger']) {
        --_c: var(--ftl-red);
      }
      .box {
        display: flex;
        gap: 12px;
        align-items: flex-start;
        padding: 10px 14px;
        background: color-mix(in srgb, var(--_c) 10%, var(--ftl-surface-sunken));
        border: 2px solid var(--_c);
        border-radius: var(--ftl-radius-sm);
        box-shadow: 0 0 0 2px var(--ftl-outline);
      }
      .icon {
        color: var(--_c);
        font-size: 20px;
        line-height: 0;
        padding-top: 2px;
      }
      .heading {
        color: var(--_c);
        font-size: 1.25em;
        margin-bottom: 2px;
      }
      .msg {
        line-height: 1.4;
      }
      :host([blink]) .box {
        animation: flash 0.9s steps(1) infinite;
      }
      @keyframes flash {
        50% {
          border-color: transparent;
          box-shadow:
            0 0 0 2px var(--ftl-outline),
            0 0 0 transparent;
        }
      }
      :host([blink]) .heading {
        animation: fade 0.9s steps(1) infinite;
      }
      @keyframes fade {
        50% {
          opacity: 0.35;
        }
      }
      :host([banner]) .box {
        justify-content: center;
        align-items: center;
        text-align: center;
        padding: 10px 40px;
        border-width: 3px;
        background: color-mix(in srgb, var(--_c) 14%, rgb(0 0 0 / 0.75));
      }
      :host([banner]) .heading {
        font-size: 2.6em;
        margin: 0;
        letter-spacing: 0.18em;
      }
      :host([banner]) .icon {
        display: none;
      }
      @media (prefers-reduced-motion: reduce) {
        :host([blink]) .box,
        :host([blink]) .heading {
          animation: none;
        }
      }
    `
		];
	}
	render() {
		return k`<div class="box" role=${this.variant === "danger" || this.variant === "warning" ? "alert" : "status"}>
      <span class="icon"><slot name="icon">${this.variant === "info" ? U.bolt : this.variant === "success" ? U.check : U.warning}</slot></span>
      <div>
        ${this.heading ? k`<div class="heading label">${this.heading}</div>` : M}
        <div class="msg"><slot></slot></div>
      </div>
    </div>`;
	}
}, Oe = class extends V {
	static {
		this.properties = {
			variant: {
				type: String,
				reflect: !0
			},
			solid: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this.variant = "default", this.solid = !1;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: inline-block;
        vertical-align: middle;
        --_c: var(--ftl-line);
      }
      :host([variant='accent']) {
        --_c: var(--ftl-accent);
      }
      :host([variant='green']) {
        --_c: var(--ftl-green);
      }
      :host([variant='yellow']) {
        --_c: var(--ftl-yellow);
      }
      :host([variant='red']) {
        --_c: var(--ftl-red);
      }
      :host([variant='blue']) {
        --_c: var(--ftl-blue);
      }
      :host([variant='purple']) {
        --_c: var(--ftl-purple);
      }
      span {
        display: inline-block;
        padding: 3px 7px 1px;
        font-size: 0.95em;
        color: var(--_c);
        border: 2px solid var(--_c);
        border-radius: 3px;
        background: var(--ftl-surface-sunken);
      }
      :host([solid]) span {
        background: var(--_c);
        color: var(--ftl-text-invert);
      }
    `
		];
	}
	render() {
		return k`<span class="label"><slot></slot></span>`;
	}
}, J = {
	ATTRIBUTE: 1,
	CHILD: 2,
	PROPERTY: 3,
	BOOLEAN_ATTRIBUTE: 4,
	EVENT: 5,
	ELEMENT: 6
}, ke = (e) => (...t) => ({
	_$litDirective$: e,
	values: t
}), Ae = class {
	constructor(e) {}
	get _$AU() {
		return this._$AM._$AU;
	}
	_$AT(e, t, n) {
		this._$Ct = e, this._$AM = t, this._$Ci = n;
	}
	_$AS(e, t) {
		return this.update(e, t);
	}
	update(e, t) {
		return this.render(...t);
	}
}, Y = ke(class extends Ae {
	constructor(e) {
		if (super(e), this._set = /* @__PURE__ */ new Set(), e.type !== J.ATTRIBUTE || e.name !== "style") throw Error("cssom() can only be used in the style attribute");
	}
	render(e) {
		return j;
	}
	update(e, [t]) {
		let n = e.element.style;
		for (let e of this._set) t[e] ?? (n.removeProperty(e), this._set.delete(e));
		for (let [e, r] of Object.entries(t)) r != null && (n.setProperty(e, String(r)), this._set.add(e));
		return j;
	}
}), je = class extends V {
	static {
		this.properties = {
			value: { type: Number },
			max: { type: Number },
			segments: { type: Number },
			color: {
				type: String,
				reflect: !0
			},
			label: { type: String },
			showValue: {
				type: Boolean,
				attribute: "show-value"
			},
			size: {
				type: String,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this.value = 0, this.max = 30, this.segments = void 0, this.color = "auto", this.label = "", this.showValue = !1, this.size = "md";
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: block;
        --_h: 18px;
      }
      :host([size='sm']) {
        --_h: 10px;
      }
      :host([size='lg']) {
        --_h: 28px;
      }
      .top {
        display: flex;
        justify-content: space-between;
        align-items: baseline;
        margin-bottom: 4px;
        font-size: 1.1em;
      }
      .top:empty {
        display: none;
      }
      .value {
        font-family: var(--ftl-font-mono);
        font-size: 1.15em;
        color: var(--ftl-text-dim);
      }
      .track {
        display: flex;
        gap: 2px;
        height: var(--_h);
        padding: 3px;
        background: var(--ftl-surface-sunken);
        border: 2px solid var(--ftl-line);
        border-radius: var(--ftl-radius-sm);
        box-shadow: 0 0 0 2px var(--ftl-outline);
        box-sizing: content-box;
      }
      .seg {
        flex: 1;
        background: var(--ftl-unpowered);
        opacity: 0.55;
        transition: background var(--ftl-duration);
      }
      .seg.on {
        background: var(--_c);
        opacity: 1;
        box-shadow: inset 0 -3px 0 rgb(0 0 0 / 0.25);
      }
      .fill {
        height: 100%;
        background: var(--_c);
        box-shadow: inset 0 -3px 0 rgb(0 0 0 / 0.25);
        transition:
          width 240ms ease-out,
          background var(--ftl-duration);
      }
    `
		];
	}
	render() {
		let e = Math.max(1, this.max), t = q(this.value, 0, e), n = t / e, r = this.segments ?? (e <= 40 ? e : 0), i = Ee(this.color, n), a = Math.round(n * r);
		return k`
      ${this.label || this.showValue ? k`<div class="top">
            <span class="label"><slot name="label">${this.label}</slot></span>
            ${this.showValue ? k`<span class="value">${t} / ${e}</span>` : M}
          </div>` : M}
      <div
        class="track"
        part="track"
        role="meter"
        aria-label=${this.label || "meter"}
        aria-valuemin="0"
        aria-valuemax=${e}
        aria-valuenow=${t}
        style=${Y({ "--_c": i })}
      >
        ${r > 0 ? Array.from({ length: r }, (e, t) => k`<div class="seg ${t < a ? "on" : ""}" part="segment"></div>`) : k`<div class="fill" style=${Y({ width: `${n * 100}%` })}></div>`}
      </div>
    `;
	}
}, X = (e) => e ?? M, Me = class extends V {
	static {
		this.formAssociated = !0;
	}
	static {
		this.properties = {
			variant: {
				type: String,
				reflect: !0
			},
			size: {
				type: String,
				reflect: !0
			},
			disabled: {
				type: Boolean,
				reflect: !0
			},
			pulse: {
				type: Boolean,
				reflect: !0
			},
			type: { type: String },
			href: { type: String },
			target: { type: String },
			a11yLabel: {
				type: String,
				attribute: "aria-label"
			},
			a11yPressed: {
				type: String,
				attribute: "aria-pressed"
			},
			a11yExpanded: {
				type: String,
				attribute: "aria-expanded"
			},
			a11yHaspopup: {
				type: String,
				attribute: "aria-haspopup"
			}
		};
	}
	static {
		this.shadowRootOptions = {
			...V.shadowRootOptions,
			delegatesFocus: !0
		};
	}
	constructor() {
		super(), this._onClick = (e) => {
			if (this.disabled) {
				e.preventDefault(), e.stopImmediatePropagation();
				return;
			}
			let t = this._internals.form;
			t && !this.href && (this.type === "submit" && t.requestSubmit(), this.type === "reset" && t.reset());
		}, this.variant = "default", this.size = "md", this.disabled = !1, this.pulse = !1, this.type = "button", this.href = "", this.target = "", this._internals = this.attachInternals(), this.addEventListener("click", this._onClick);
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: inline-block;
        --_line: var(--ftl-line);
        --_fg: var(--ftl-text);
        --_hover: var(--ftl-accent);
        --_glow: var(--ftl-accent-glow);
      }
      :host([variant='primary']) {
        --_line: var(--ftl-green);
        --_fg: var(--ftl-green);
        --_glow: var(--ftl-green-glow);
      }
      :host([variant='danger']) {
        --_line: var(--ftl-red);
        --_fg: var(--ftl-red);
        --_hover: var(--ftl-red);
        --_glow: var(--ftl-red-glow);
      }
      :host([variant='ghost']) {
        --_line: transparent;
      }
      .control {
        all: unset;
        box-sizing: border-box;
        display: inline-flex;
        align-items: center;
        justify-content: center;
        gap: 0.45em;
        width: 100%;
        cursor: pointer;
        user-select: none;
        color: var(--_fg);
        background: var(--ftl-surface-raised);
        border: var(--ftl-border-width) solid var(--_line);
        border-radius: var(--ftl-radius);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          inset 0 -3px 0 rgb(0 0 0 / 0.35);
        padding: 0.42em 1.1em 0.36em;
        font-size: 1.3em;
        transition:
          color var(--ftl-duration),
          border-color var(--ftl-duration),
          background var(--ftl-duration),
          box-shadow var(--ftl-duration);
      }
      :host([variant='ghost']) .control {
        background: transparent;
        box-shadow: none;
      }
      :host([size='sm']) .control {
        font-size: 1.05em;
        padding: 0.32em 0.8em 0.26em;
        border-width: 2px;
      }
      :host([size='lg']) .control {
        font-size: 1.75em;
        padding: 0.4em 1.4em 0.34em;
      }
      .control:hover {
        color: var(--_hover);
        border-color: var(--_hover);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          inset 0 -3px 0 rgb(0 0 0 / 0.35),
          0 0 14px var(--_glow);
      }
      .control:active {
        color: var(--ftl-text-invert);
        background: var(--_hover);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          inset 0 3px 0 rgb(0 0 0 / 0.25);
      }
      .control:focus-visible {
        outline: 2px solid var(--ftl-accent);
        outline-offset: 4px;
      }
      :host([disabled]) .control {
        cursor: not-allowed;
        color: var(--ftl-text-dim);
        border-color: var(--ftl-line-dim);
        background: var(--ftl-surface-sunken);
        box-shadow: 0 0 0 2px var(--ftl-outline);
      }
      :host([pulse]:not([disabled])) .control {
        animation: pulse 1.4s ease-in-out infinite;
      }
      @keyframes pulse {
        50% {
          box-shadow:
            0 0 0 2px var(--ftl-outline),
            0 0 22px var(--_glow),
            inset 0 0 12px var(--_glow);
        }
      }
      @media (prefers-reduced-motion: reduce) {
        :host([pulse]) .control {
          animation: none;
        }
      }
      ::slotted(svg),
      ::slotted([slot='icon']) {
        width: 0.9em;
        height: 0.9em;
      }
    `
		];
	}
	render() {
		let e = k`<slot name="icon"></slot><span class="label" part="label"><slot></slot></span>`;
		return this.href ? k`<a
        class="control"
        part="control"
        href=${X(this.disabled ? void 0 : this.href)}
        target=${this.target || "_self"}
        aria-disabled=${this.disabled ? "true" : "false"}
        aria-label=${X(this.a11yLabel ?? void 0)}
        >${e}</a
      >` : k`<button
      class="control"
      part="control"
      type="button"
      ?disabled=${this.disabled}
      aria-label=${X(this.a11yLabel ?? void 0)}
      aria-pressed=${X(this.a11yPressed ?? void 0)}
      aria-expanded=${X(this.a11yExpanded ?? void 0)}
      aria-haspopup=${X(this.a11yHaspopup ?? void 0)}
    >
      ${e}
    </button>`;
	}
}, Ne = class extends V {
	static {
		this.properties = {
			value: { type: String },
			variant: {
				type: String,
				reflect: !0
			},
			disabled: {
				type: Boolean,
				reflect: !0
			},
			index: { type: Number }
		};
	}
	constructor() {
		super(), this.value = "", this.variant = "default", this.disabled = !1, this.index = 0;
	}
	static {
		this.styles = [W, o`
      :host {
        display: block;
      }
      button {
        all: unset;
        box-sizing: border-box;
        display: flex;
        gap: 0.5em;
        width: 100%;
        padding: 3px 6px;
        cursor: pointer;
        color: var(--ftl-text);
        line-height: 1.35;
        border-radius: 2px;
      }
      :host([variant='special']) button {
        color: var(--ftl-blue);
      }
      :host([variant='danger']) button {
        color: var(--ftl-red);
      }
      button:hover,
      button:focus-visible {
        color: var(--ftl-accent);
        background: rgb(255 255 255 / 0.04);
        outline: none;
      }
      :host([variant='danger']) button:hover,
      :host([variant='danger']) button:focus-visible {
        color: var(--ftl-red);
        background: color-mix(in srgb, var(--ftl-red) 12%, transparent);
      }
      button:focus-visible {
        box-shadow: inset 2px 0 0 var(--ftl-accent);
      }
      :host([disabled]) button {
        cursor: not-allowed;
        color: var(--ftl-text-dim);
        background: none;
      }
      .n {
        flex: none;
        font-variant-numeric: tabular-nums;
      }
    `];
	}
	choose() {
		this.disabled || this.dispatchEvent(new CustomEvent("ftl-choose", {
			detail: { value: this.value || String(this.index) },
			bubbles: !0,
			composed: !0,
			cancelable: !0
		}));
	}
	focus(e) {
		this.renderRoot.querySelector("button")?.focus(e);
	}
	render() {
		return k`<button part="control" aria-disabled=${this.disabled ? "true" : "false"} @click=${this.choose}>
      <span class="n">${this.index}.</span><span><slot></slot></span>
    </button>`;
	}
}, Pe = class extends V {
	static {
		this.properties = { globalKeys: {
			type: Boolean,
			attribute: "global-keys"
		} };
	}
	constructor() {
		super(), this._number = () => {
			this._choices.forEach((e, t) => {
				e.index = t + 1, e.setAttribute("role", "listitem");
			});
		}, this._onKey = (e) => {
			if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey) return;
			let t = this._choices;
			if (/^[1-9]$/.test(e.key)) {
				let n = t[Number(e.key) - 1];
				n && (e.preventDefault(), n.choose());
			} else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
				let n = t[(t.findIndex((e) => e === document.activeElement || e.matches(":focus-within")) + (e.key === "ArrowDown" ? 1 : -1) + t.length) % t.length];
				n && (e.preventDefault(), n.focus());
			}
		}, this.globalKeys = !1;
	}
	static {
		this.styles = [W, o`
      :host {
        display: block;
      }
      [role='list'] {
        display: flex;
        flex-direction: column;
        gap: 2px;
      }
    `];
	}
	get _choices() {
		return [...this.querySelectorAll(":scope > ftl-choice")];
	}
	connectedCallback() {
		super.connectedCallback(), this.addEventListener("keydown", this._onKey), this.globalKeys && document.addEventListener("keydown", this._onKey);
	}
	disconnectedCallback() {
		super.disconnectedCallback(), this.removeEventListener("keydown", this._onKey), document.removeEventListener("keydown", this._onKey);
	}
	updated(e) {
		e.has("globalKeys") && (document.removeEventListener("keydown", this._onKey), this.globalKeys && this.isConnected && document.addEventListener("keydown", this._onKey));
	}
	render() {
		return k`<div role="list"><slot @slotchange=${this._number}></slot></div>`;
	}
}, Fe = class extends V {
	static {
		this.properties = {
			name: { type: String },
			health: { type: Number },
			maxHealth: {
				type: Number,
				attribute: "max-health"
			},
			selected: {
				type: Boolean,
				reflect: !0
			},
			selectable: {
				type: Boolean,
				reflect: !0
			},
			status: {
				type: String,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this._hasSub = !1, this.name = "", this.health = 100, this.maxHealth = 100, this.selected = !1, this.selectable = !1, this.status = "";
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: block;
        min-width: 180px;
      }
      .row {
        all: unset;
        box-sizing: border-box;
        display: flex;
        align-items: center;
        gap: 10px;
        width: 100%;
        padding: 6px 10px 6px 6px;
        background: var(--ftl-surface-sunken);
        border: 2px solid var(--ftl-line-dim);
        border-radius: var(--ftl-radius-sm);
        box-shadow: 0 0 0 2px var(--ftl-outline);
      }
      :host([selectable]) .row {
        cursor: pointer;
      }
      :host([selectable]) .row:hover,
      :host([selected]) .row {
        border-color: var(--ftl-accent);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          0 0 10px var(--ftl-accent-glow);
      }
      .row:focus-visible {
        outline: 2px solid var(--ftl-accent);
        outline-offset: 3px;
      }
      .tile {
        width: 40px;
        height: 40px;
        flex: none;
        display: grid;
        place-items: center;
        overflow: hidden;
        background: var(--ftl-surface-raised);
        border: 2px solid var(--ftl-line);
        border-radius: 3px;
        color: var(--ftl-line);
        font-size: 26px;
        line-height: 0;
      }
      ::slotted(img) {
        width: 100%;
        height: 100%;
        object-fit: cover;
        image-rendering: pixelated;
      }
      .info {
        flex: 1;
        min-width: 0;
      }
      .name {
        font-size: 1.2em;
        white-space: nowrap;
        overflow: hidden;
        text-overflow: ellipsis;
      }
      :host([selected]) .name {
        color: var(--ftl-accent);
      }
      .sub {
        font-size: 0.8em;
        color: var(--ftl-text-dim);
      }
      .sub:not(.has) {
        display: none;
      }
      .hp {
        margin-top: 4px;
        height: 6px;
        background: var(--ftl-unpowered);
        box-shadow: 0 0 0 1px var(--ftl-outline);
      }
      .hp > div {
        height: 100%;
        transition: width 200ms ease-out;
      }
      :host([status='offline']) .row {
        opacity: 0.5;
      }
      :host([status='injured']) .tile {
        border-color: var(--ftl-red);
      }
      :host([status='away']) .tile {
        border-style: dashed;
      }
    `
		];
	}
	_onClick() {
		this.selectable && (this.selected = !this.selected, this.dispatchEvent(new CustomEvent("ftl-select", {
			detail: { selected: this.selected },
			bubbles: !0,
			composed: !0
		})));
	}
	render() {
		let e = Math.max(1, this.maxHealth), t = q(this.health, 0, e), n = t / e, r = k`
      <span class="tile"><slot name="avatar">${U.crew}</slot></span>
      <span class="info">
        <div class="name label">${this.name}</div>
        <div class="sub ${this._hasSub ? "has" : ""}">
          <slot
            @slotchange=${(e) => {
			this._hasSub = e.target.assignedNodes({ flatten: !0 }).some((e) => e.nodeType === 1 || e.textContent?.trim()), this.requestUpdate();
		}}
          ></slot>
        </div>
        <div
          class="hp"
          role="meter"
          aria-label="Health"
          aria-valuemin="0"
          aria-valuemax=${e}
          aria-valuenow=${t}
        >
          <div style=${Y({
			width: `${n * 100}%`,
			background: Te(n)
		})}></div>
        </div>
      </span>
    `;
		return this.selectable ? k`<button class="row" aria-pressed=${this.selected ? "true" : "false"} @click=${this._onClick}>
          ${r}
        </button>` : k`<div class="row">${r}</div>${M}`;
	}
}, Ie = class extends V {
	static {
		this.properties = {
			open: {
				type: Boolean,
				reflect: !0
			},
			heading: { type: String },
			dismissible: {
				type: Boolean,
				reflect: !0
			},
			variant: {
				type: String,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this._slots = /* @__PURE__ */ new Set(), this._onNativeClose = () => {
			this.open = !1;
			let e = this._returnValue;
			this._returnValue = void 0, this.dispatchEvent(new CustomEvent("ftl-close", {
				detail: { value: e },
				bubbles: !0,
				composed: !0
			}));
		}, this._onChoose = (e) => {
			let t = e.detail;
			queueMicrotask(() => {
				e.defaultPrevented || this.close(t?.value);
			});
		}, this.open = !1, this.heading = "", this.dismissible = !1, this.variant = "event";
	}
	static {
		this.styles = [
			W,
			G,
			K,
			o`
      dialog {
        padding: 0;
        margin: auto;
        width: min(560px, calc(100vw - 32px));
        max-height: calc(100dvh - 48px);
        color: var(--ftl-text);
        overflow: visible;
      }
      dialog::backdrop {
        background: var(--ftl-overlay);
      }
      dialog[open] {
        animation: in 160ms ease-out;
      }
      @keyframes in {
        from {
          opacity: 0;
          transform: scale(0.96);
        }
      }
      @media (prefers-reduced-motion: reduce) {
        dialog[open] {
          animation: none;
        }
      }
      :host([variant='event']) .frame {
        background: var(--ftl-surface-event);
      }
      :host([variant='danger']) .frame {
        border-color: var(--ftl-red);
      }
      .inner {
        display: flex;
        flex-direction: column;
        max-height: calc(100dvh - 48px);
      }
      header {
        display: flex;
        align-items: flex-start;
        justify-content: space-between;
      }
      h2 {
        margin: -1px 0 0 -1px;
        font-size: 1.45em;
        font-weight: normal;
        background: var(--ftl-line);
        color: var(--ftl-text-invert);
        padding: 6px 18px 4px 14px;
        border-radius: calc(var(--ftl-radius) - 3px) 0 var(--ftl-radius) 0;
        clip-path: polygon(0 0, 100% 0, 100% 60%, calc(100% - 10px) 100%, 0 100%);
      }
      :host([variant='danger']) h2 {
        background: var(--ftl-red);
      }
      .close {
        all: unset;
        cursor: pointer;
        margin: 8px 10px 0 auto;
        padding: 4px;
        line-height: 0;
        color: var(--ftl-text-dim);
        font-size: 18px;
      }
      .close:hover {
        color: var(--ftl-accent);
      }
      .close:focus-visible {
        outline: 2px solid var(--ftl-accent);
      }
      .body {
        padding: 14px 20px 6px;
        line-height: 1.45;
        overflow: auto;
      }
      .choices {
        padding: 6px 14px 16px;
      }
      footer {
        display: flex;
        justify-content: flex-end;
        gap: var(--ftl-gap);
        padding: 0 16px 16px;
      }
      footer.empty,
      .choices.empty {
        display: none;
      }
    `
		];
	}
	get _dialog() {
		return this.renderRoot.querySelector("dialog");
	}
	show() {
		this.open = !0;
	}
	close(e) {
		this._returnValue = e, this.open = !1;
	}
	updated(e) {
		if (!e.has("open")) return;
		let t = this._dialog;
		t && (this.open && !t.open ? (t.showModal(), this.dispatchEvent(new CustomEvent("ftl-open", {
			bubbles: !0,
			composed: !0
		}))) : !this.open && t.open && t.close());
	}
	_onCancel(e) {
		this.dismissible || e.preventDefault();
	}
	_onBackdrop(e) {
		this.dismissible && e.target === this._dialog && this.close();
	}
	_slotChange(e) {
		let t = e.target;
		t.assignedNodes({ flatten: !0 }).length ? this._slots.add(t.name) : this._slots.delete(t.name), this.requestUpdate();
	}
	connectedCallback() {
		super.connectedCallback(), this.addEventListener("ftl-choose", this._onChoose);
	}
	disconnectedCallback() {
		super.disconnectedCallback(), this.removeEventListener("ftl-choose", this._onChoose);
	}
	render() {
		return k`<dialog
      class="frame"
      part="dialog"
      aria-label=${this.heading || M}
      @close=${this._onNativeClose}
      @cancel=${this._onCancel}
      @click=${this._onBackdrop}
    >
      <div class="inner">
        ${this.heading || this.dismissible ? k`<header>
              ${this.heading ? k`<h2 class="label">${this.heading}</h2>` : M}
              ${this.dismissible ? k`<button class="close" aria-label="Close" @click=${() => this.close()}>${U.close}</button>` : M}
            </header>` : M}
        <div class="body"><slot></slot></div>
        <div class="choices ${this._slots.has("choices") ? "" : "empty"}">
          <slot name="choices" @slotchange=${this._slotChange}></slot>
        </div>
        <footer class=${this._slots.has("footer") ? "" : "empty"}>
          <slot name="footer" @slotchange=${this._slotChange}></slot>
        </footer>
      </div>
    </dialog>`;
	}
}, { I: Le } = Ce, Re = (e) => e.strings === void 0, ze = {}, Be = (e, t = ze) => e._$AH = t, Z = ke(class extends Ae {
	constructor(e) {
		if (super(e), e.type !== J.PROPERTY && e.type !== J.ATTRIBUTE && e.type !== J.BOOLEAN_ATTRIBUTE) throw Error("The `live` directive is not allowed on child or event bindings");
		if (!Re(e)) throw Error("`live` bindings can only contain a single expression");
	}
	render(e) {
		return e;
	}
	update(e, [t]) {
		if (t === j || t === M) return t;
		let n = e.element, r = e.name;
		if (e.type === J.PROPERTY) {
			if (t === n[r]) return j;
		} else if (e.type === J.BOOLEAN_ATTRIBUTE) {
			if (!!t === n.hasAttribute(r)) return j;
		} else if (e.type === J.ATTRIBUTE && n.getAttribute(r) === t + "") return j;
		return Be(e), t;
	}
}), Q = class extends V {
	static {
		this.formAssociated = !0;
	}
	static {
		this.shadowRootOptions = {
			...V.shadowRootOptions,
			delegatesFocus: !0
		};
	}
	static {
		this.properties = {
			name: { type: String },
			disabled: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this.name = "", this.disabled = !1, this._internals = this.attachInternals();
	}
	get form() {
		return this._internals.form;
	}
	_emit(e) {
		this.dispatchEvent(new Event(e, {
			bubbles: !0,
			composed: e === "input"
		}));
	}
	formDisabledCallback(e) {
		this.disabled = e;
	}
}, Ve = class extends Q {
	static {
		this.properties = {
			checked: {
				type: Boolean,
				reflect: !0
			},
			value: { type: String }
		};
	}
	constructor() {
		super(), this._initial = !1, this.checked = !1, this.value = "on";
	}
	static {
		this.styles = [W, o`
      :host {
        display: inline-block;
      }
      label {
        display: inline-flex;
        align-items: center;
        gap: 10px;
        cursor: pointer;
        user-select: none;
      }
      input {
        position: absolute;
        opacity: 0;
        width: 1px;
        height: 1px;
      }
      .box {
        display: grid;
        place-items: center;
        width: 22px;
        height: 22px;
        flex: none;
        background: var(--ftl-surface-sunken);
        border: 2px solid var(--ftl-line);
        border-radius: 3px;
        box-shadow: 0 0 0 2px var(--ftl-outline);
        color: var(--ftl-green);
        font-size: 15px;
        line-height: 0;
      }
      .box svg {
        visibility: hidden;
      }
      input:checked + .box svg {
        visibility: visible;
      }
      label:hover .box,
      input:focus-visible + .box {
        border-color: var(--ftl-accent);
      }
      label:hover {
        color: var(--ftl-accent);
      }
      input:focus-visible + .box {
        outline: 2px solid var(--ftl-accent);
        outline-offset: 3px;
      }
      :host([disabled]) label {
        cursor: not-allowed;
        color: var(--ftl-text-dim);
      }
      :host([disabled]) .box {
        border-color: var(--ftl-line-dim);
        color: var(--ftl-line-dim);
      }
    `];
	}
	connectedCallback() {
		super.connectedCallback(), this._initial = this.checked;
	}
	formResetCallback() {
		this.checked = this._initial;
	}
	willUpdate() {
		this._internals.setFormValue(this.checked ? this.value : null);
	}
	_onChange(e) {
		this.checked = e.target.checked, this._emit("change");
	}
	render() {
		return k`<label>
      <input
        type="checkbox"
        .checked=${Z(this.checked)}
        ?disabled=${this.disabled}
        @change=${this._onChange}
      /><span class="box">${U.check}</span><span><slot></slot></span>
    </label>`;
	}
}, $ = class extends Q {
	static {
		this.properties = {
			checked: {
				type: Boolean,
				reflect: !0
			},
			onLabel: {
				type: String,
				attribute: "on-label"
			},
			offLabel: {
				type: String,
				attribute: "off-label"
			}
		};
	}
	constructor() {
		super(), this._initial = !1, this.checked = !1, this.onLabel = "On", this.offLabel = "Off";
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: inline-flex;
        align-items: center;
        gap: 12px;
      }
      button {
        all: unset;
        display: inline-flex;
        cursor: pointer;
        border: 2px solid var(--ftl-line);
        border-radius: var(--ftl-radius-sm);
        box-shadow: 0 0 0 2px var(--ftl-outline);
        overflow: hidden;
        background: var(--ftl-surface-sunken);
      }
      button:focus-visible {
        outline: 2px solid var(--ftl-accent);
        outline-offset: 3px;
      }
      button:hover {
        border-color: var(--ftl-accent);
      }
      .seg {
        padding: 5px 12px 3px;
        font-size: 1.1em;
        color: var(--ftl-text-dim);
        min-width: 3.2em;
        text-align: center;
      }
      :host([checked]) .on {
        background: var(--ftl-green);
        color: var(--ftl-text-invert);
      }
      :host(:not([checked])) .off {
        background: var(--ftl-line);
        color: var(--ftl-text-invert);
      }
      :host([disabled]) button {
        cursor: not-allowed;
        opacity: 0.5;
        border-color: var(--ftl-line-dim);
      }
      .text:empty {
        display: none;
      }
    `
		];
	}
	connectedCallback() {
		super.connectedCallback(), this._initial = this.checked;
	}
	formResetCallback() {
		this.checked = this._initial;
	}
	willUpdate() {
		this._internals.setFormValue(this.checked ? "on" : null);
	}
	_toggle() {
		this.disabled || (this.checked = !this.checked, this._emit("change"));
	}
	render() {
		return k`
      <button
        role="switch"
        aria-checked=${this.checked ? "true" : "false"}
        aria-labelledby="text"
        ?disabled=${this.disabled}
        @click=${this._toggle}
      >
        <span class="seg on label">${this.onLabel}</span><span class="seg off label">${this.offLabel}</span>
      </button>
      <span class="text" id="text"><slot></slot></span>
    `;
	}
}, He = class extends Q {
	static {
		this.properties = {
			value: { type: Number },
			min: { type: Number },
			max: { type: Number },
			step: { type: Number },
			label: { type: String },
			showValue: {
				type: Boolean,
				attribute: "show-value"
			}
		};
	}
	constructor() {
		super(), this._initial = 0, this.value = 5, this.min = 0, this.max = 10, this.step = 1, this.label = "", this.showValue = !1;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: block;
      }
      .top {
        display: flex;
        justify-content: space-between;
        margin-bottom: 6px;
        font-size: 1.1em;
      }
      .val {
        font-family: var(--ftl-font-mono);
        color: var(--ftl-text-dim);
        font-size: 1.15em;
      }
      .wrap {
        position: relative;
        padding: 3px;
        background: var(--ftl-surface-sunken);
        border: 2px solid var(--ftl-line);
        border-radius: var(--ftl-radius-sm);
        box-shadow: 0 0 0 2px var(--ftl-outline);
      }
      .wrap:hover,
      .wrap:focus-within {
        border-color: var(--ftl-accent);
      }
      .wrap:has(input:focus-visible) {
        outline: 2px solid var(--ftl-accent);
        outline-offset: 3px;
      }
      .segs {
        display: flex;
        gap: 3px;
        height: 16px;
      }
      .seg {
        flex: 1;
        background: var(--ftl-unpowered);
        opacity: 0.55;
      }
      .seg.on {
        background: var(--ftl-green);
        opacity: 1;
      }
      .fill {
        height: 100%;
        background: var(--ftl-green);
      }
      input {
        position: absolute;
        inset: 0;
        width: 100%;
        height: 100%;
        margin: 0;
        opacity: 0;
        cursor: pointer;
      }
      :host([disabled]) .wrap {
        opacity: 0.5;
        border-color: var(--ftl-line-dim);
      }
      :host([disabled]) input {
        cursor: not-allowed;
      }
    `
		];
	}
	connectedCallback() {
		super.connectedCallback(), this._initial = this.value;
	}
	formResetCallback() {
		this.value = this._initial;
	}
	willUpdate() {
		this._internals.setFormValue(String(this.value));
	}
	_onInput(e) {
		this.value = Number(e.target.value), this._emit("input");
	}
	render() {
		let e = Math.max(1e-9, this.max - this.min), t = q(this.value, this.min, this.max), n = (t - this.min) / e, r = Math.round(e / (this.step || 1)), i = Math.round(n * r);
		return k`
      ${this.label || this.showValue ? k`<div class="top">
            <span class="label" id="lbl">${this.label}</span>
            ${this.showValue ? k`<span class="val">${t}</span>` : M}
          </div>` : M}
      <div class="wrap">
        <div class="segs">
          ${r <= 40 ? Array.from({ length: r }, (e, t) => k`<div class="seg ${t < i ? "on" : ""}"></div>`) : k`<div class="fill" style=${Y({ width: `${n * 100}%` })}></div>`}
        </div>
        <input
          type="range"
          aria-labelledby=${this.label ? "lbl" : M}
          .min=${String(this.min)}
          .max=${String(this.max)}
          .step=${String(this.step)}
          .value=${Z(String(t))}
          ?disabled=${this.disabled}
          @input=${this._onInput}
          @change=${() => this._emit("change")}
        />
      </div>
    `;
	}
}, Ue = class extends Q {
	static {
		this.properties = {
			autogrow: {
				type: Boolean,
				reflect: !0
			},
			a11yLabel: {
				type: String,
				attribute: "aria-label"
			},
			value: { type: String },
			label: { type: String },
			placeholder: { type: String },
			type: { type: String },
			multiline: {
				type: Boolean,
				reflect: !0
			},
			rows: { type: Number },
			required: {
				type: Boolean,
				reflect: !0
			},
			maxlength: { type: Number },
			autocomplete: { type: String },
			hint: { type: String }
		};
	}
	constructor() {
		super(), this._initial = "", this.value = "", this.label = "", this.placeholder = "", this.type = "text", this.multiline = !1, this.autogrow = !1, this.rows = 4, this.required = !1, this.maxlength = void 0, this.autocomplete = "", this.hint = "";
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: block;
      }
      label {
        display: block;
        margin-bottom: 6px;
        font-size: 1.1em;
      }
      .field {
        display: block;
        width: 100%;
        font: inherit;
        color: var(--ftl-text);
        background: var(--ftl-surface-sunken);
        border: 2px solid var(--ftl-line);
        border-radius: var(--ftl-radius-sm);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          inset 0 2px 0 rgb(0 0 0 / 0.4);
        padding: 8px 10px;
        caret-color: var(--ftl-accent);
        resize: vertical;
      }
      :host([autogrow]) textarea.field {
        resize: none;
        max-height: var(--ftl-input-max-height, 12em);
        overflow-y: auto;
      }
      .field::placeholder {
        color: var(--ftl-text-dim);
        opacity: 0.8;
      }
      .field:hover {
        border-color: var(--ftl-accent);
      }
      .field:focus {
        outline: none;
        border-color: var(--ftl-accent);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          0 0 12px var(--ftl-accent-glow);
      }
      .field:disabled {
        cursor: not-allowed;
        color: var(--ftl-text-dim);
        border-color: var(--ftl-line-dim);
      }
      .hint {
        margin-top: 5px;
        font-size: 0.82em;
        color: var(--ftl-text-dim);
      }
    `
		];
	}
	connectedCallback() {
		super.connectedCallback(), this._initial = this.value;
	}
	formResetCallback() {
		this.value = this._initial;
	}
	updated() {
		this._internals.setFormValue(this.value);
		let e = this.renderRoot.querySelector(".field");
		e && !e.validity.valid ? this._internals.setValidity(e.validity, e.validationMessage, e) : this._internals.setValidity({}), e && this.multiline && this.autogrow && (e.style.height = "auto", e.style.height = `${e.scrollHeight + e.offsetHeight - e.clientHeight}px`);
	}
	focus(e) {
		this.renderRoot.querySelector(".field")?.focus(e);
	}
	_onInput(e) {
		this.value = e.target.value, this._emit("input");
	}
	render() {
		let e = {
			id: "f",
			class: "field"
		}, t = this.multiline ? k`<textarea
          id=${e.id}
          class=${e.class}
          rows=${this.rows}
          placeholder=${this.placeholder || M}
          maxlength=${this.maxlength ?? M}
          ?required=${this.required}
          ?disabled=${this.disabled}
          aria-label=${this.a11yLabel || M}
          aria-describedby=${this.hint ? "hint" : M}
          .value=${Z(this.value)}
          @input=${this._onInput}
          @change=${() => this._emit("change")}
        ></textarea>` : k`<input
          id=${e.id}
          class=${e.class}
          type=${this.type}
          placeholder=${this.placeholder || M}
          maxlength=${this.maxlength ?? M}
          autocomplete=${this.autocomplete || M}
          ?required=${this.required}
          ?disabled=${this.disabled}
          aria-label=${this.a11yLabel || M}
          aria-describedby=${this.hint ? "hint" : M}
          .value=${Z(this.value)}
          @input=${this._onInput}
          @change=${() => this._emit("change")}
        />`;
		return k`
      ${this.label ? k`<label class="label" for="f">${this.label}</label>` : M} ${t}
      ${this.hint ? k`<div class="hint" id="hint">${this.hint}</div>` : M}
    `;
	}
}, We = class extends V {
	static {
		this.properties = {
			name: {
				type: String,
				reflect: !0
			},
			label: { type: String }
		};
	}
	constructor() {
		super(), this.name = "bolt", this.label = "";
	}
	static {
		this.styles = [W, o`
      :host {
        display: inline-block;
        vertical-align: -0.125em;
        line-height: 0;
        color: inherit;
        font-size: inherit;
      }
      span {
        display: inline-block;
        line-height: 0;
      }
    `];
	}
	render() {
		let e = U[this.name];
		return e ? this.label ? k`<span role="img" aria-label=${this.label}>${e}</span>` : k`<span aria-hidden="true">${e}</span>` : M;
	}
}, Ge = class extends V {
	static {
		this.properties = {
			heading: { type: String },
			variant: {
				type: String,
				reflect: !0
			},
			flush: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this._hasFooter = !1, this._hasActions = !1, this.heading = "", this.variant = "default", this.flush = !1;
	}
	static {
		this.styles = [
			W,
			G,
			K,
			o`
      :host {
        display: block;
        --_bg: var(--ftl-surface);
        --_line: var(--ftl-line);
      }
      :host([variant='event']) {
        --_bg: var(--ftl-surface-event);
      }
      :host([variant='danger']) {
        --_line: var(--ftl-red);
      }
      :host([variant='sunken']) {
        --_bg: var(--ftl-surface-sunken);
        --_line: var(--ftl-line-dim);
      }
      .frame {
        position: relative;
        background: var(--_bg);
        border-color: var(--_line);
        height: 100%;
        display: flex;
        flex-direction: column;
      }
      :host([variant='danger']) .frame {
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          inset 0 0 0 2px rgb(0 0 0 / 0.45),
          0 0 22px var(--ftl-red-glow);
      }
      header {
        display: flex;
        align-items: flex-end;
        justify-content: space-between;
        gap: var(--ftl-gap);
        min-height: 0;
      }
      .tab {
        background: var(--_line);
        color: var(--ftl-text-invert);
        font-size: 1.35em;
        padding: 6px 18px 4px 14px;
        margin: -1px 0 0 -1px;
        border-radius: calc(var(--ftl-radius) - 3px) 0 var(--ftl-radius) 0;
        clip-path: polygon(0 0, 100% 0, 100% 60%, calc(100% - 10px) 100%, 0 100%);
      }
      .actions {
        padding: 6px 8px 0;
        display: flex;
        gap: 6px;
      }
      .body {
        padding: var(--ftl-pad);
        flex: 1;
        line-height: 1.4;
      }
      :host([flush]) .body {
        padding: 0;
      }
      footer {
        border-top: 2px solid var(--ftl-line-dim);
        padding: 10px var(--ftl-pad);
        display: flex;
        justify-content: flex-end;
        gap: var(--ftl-gap);
      }
      footer.empty {
        display: none;
      }
    `
		];
	}
	_slotChange(e) {
		let t = e.target, n = t.assignedNodes({ flatten: !0 }).length > 0;
		t.name === "footer" && (this._hasFooter = n), t.name === "actions" && (this._hasActions = n), this.requestUpdate();
	}
	render() {
		let e = this.heading || this._hasActions;
		return k`
      <section class="frame" part="frame" aria-label=${this.heading || M}>
        <header ?hidden=${!e}>
          ${this.heading ? k`<div class="tab label" part="heading" role="heading" aria-level="2">${this.heading}</div>` : k`<span></span>`}
          <div class="actions"><slot name="actions" @slotchange=${this._slotChange}></slot></div>
        </header>
        <div class="body" part="body"><slot></slot></div>
        <footer class=${this._hasFooter ? "" : "empty"}>
          <slot name="footer" @slotchange=${this._slotChange}></slot>
        </footer>
      </section>
    `;
	}
}, Ke = class extends V {
	static {
		this.properties = {
			capacity: { type: Number },
			power: { type: Number },
			damaged: { type: Number },
			ion: { type: Number },
			label: { type: String },
			orientation: {
				type: String,
				reflect: !0
			},
			interactive: {
				type: Boolean,
				reflect: !0
			},
			_hasIcon: { state: !0 }
		};
	}
	constructor() {
		super(), this.capacity = 4, this.power = 0, this.damaged = 0, this.ion = 0, this.label = "", this.orientation = "vertical", this.interactive = !1, this._hasIcon = !1;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: inline-flex;
        flex-direction: column;
        align-items: center;
        gap: 6px;
        --_w: var(--ftl-power-bar-length, 26px);
        --_h: var(--ftl-power-bar-thickness, 9px);
      }
      /* Horizontal: icon, label, then bars left to right, like an upgrade row. */
      :host([orientation='horizontal']) {
        flex-direction: row;
        gap: 10px;
      }
      :host([orientation='horizontal']) .icon {
        order: -2;
      }
      :host([orientation='horizontal']) .name {
        order: -1;
        min-width: var(--ftl-power-label-width, auto);
        font-size: 1.1em;
        color: var(--ftl-text);
      }
      .stack {
        display: flex;
        flex-direction: column-reverse;
        gap: 3px;
      }
      :host([orientation='horizontal']) .stack {
        flex-direction: row;
      }
      .bar {
        width: var(--_w);
        height: var(--_h);
        border: 2px solid var(--ftl-line-dim);
        background: transparent;
        box-shadow: 0 0 0 1px var(--ftl-outline);
        padding: 0;
        transition:
          background var(--ftl-duration),
          border-color var(--ftl-duration);
      }
      :host([orientation='horizontal']) .bar {
        width: var(--_h);
        height: var(--_w);
      }
      .bar.on {
        background: var(--ftl-green);
        border-color: var(--ftl-green);
        box-shadow:
          0 0 0 1px var(--ftl-outline),
          0 0 6px var(--ftl-green-glow);
      }
      .bar.ion {
        background: var(--ftl-ion);
        border-color: var(--ftl-blue);
        box-shadow:
          0 0 0 1px var(--ftl-outline),
          0 0 8px var(--ftl-blue-glow);
      }
      .bar.dmg {
        background: var(--ftl-red);
        border-color: var(--ftl-red);
        background-image: repeating-linear-gradient(
          -45deg,
          transparent 0 3px,
          rgb(0 0 0 / 0.35) 3px 5px
        );
      }
      :host([interactive]) .bar {
        cursor: pointer;
      }
      :host([interactive]) .bar:not(.dmg):hover {
        border-color: var(--ftl-accent);
      }
      .icon {
        color: var(--ftl-text);
        font-size: 22px;
        line-height: 0;
      }
      :host([data-state='damaged']) .icon {
        color: var(--ftl-red);
      }
      :host([data-state='off']) .icon {
        color: var(--ftl-line-dim);
      }
      .icon:not(.has) {
        display: none;
      }
      .name {
        font-size: 0.85em;
        color: var(--ftl-text-dim);
      }
    `
		];
	}
	_set(e) {
		if (!this.interactive) return;
		let t = Math.max(0, this.capacity - this.damaged), n = q(e === this.power ? e - 1 : e, 0, t);
		n !== this.power && (this.power = n, this.dispatchEvent(new CustomEvent("ftl-change", {
			detail: { power: n },
			bubbles: !0,
			composed: !0
		})));
	}
	render() {
		let e = Math.max(0, this.capacity), t = q(this.damaged, 0, e), n = e - t, r = q(this.power, 0, n), i = q(this.ion, 0, r);
		this.dataset.state = t >= e && e > 0 ? "damaged" : r === 0 ? "off" : "on";
		let a = Array.from({ length: e }, (e, t) => {
			let a = "";
			return t >= n ? a = "dmg" : t < r && (a = t >= r - i ? "ion" : "on"), k`<button
        class="bar ${a}"
        part="bar"
        tabindex=${this.interactive ? 0 : -1}
        aria-hidden=${this.interactive ? "false" : "true"}
        aria-label=${`Set power to ${t + 1}`}
        @click=${() => this._set(t + 1)}
      ></button>`;
		});
		return k`
      <div
        class="stack"
        role="meter"
        aria-label=${this.label || "power"}
        aria-valuemin="0"
        aria-valuemax=${e}
        aria-valuenow=${r}
        aria-valuetext=${`${r} of ${e} powered${t ? `, ${t} damaged` : ""}${i ? `, ${i} ionized` : ""}`}
      >
        ${a}
      </div>
      <div class="icon ${this._hasIcon ? "has" : ""}">
        <slot
          name="icon"
          @slotchange=${(e) => this._hasIcon = e.target.assignedNodes({ flatten: !0 }).length > 0}
        ></slot>
      </div>
      ${this.label ? k`<div class="name label">${this.label}</div>` : M}
    `;
	}
}, qe = class extends V {
	static {
		this.properties = {
			kind: {
				type: String,
				reflect: !0
			},
			value: { type: Number },
			label: { type: String },
			low: { type: Number }
		};
	}
	constructor() {
		super(), this.kind = "", this.value = 0, this.label = "", this.low = void 0;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: inline-flex;
        align-items: center;
        gap: 8px;
        padding: 4px 12px 4px 8px;
        background: var(--ftl-surface-sunken);
        border: 2px solid var(--ftl-line);
        border-radius: var(--ftl-radius-sm);
        box-shadow: 0 0 0 2px var(--ftl-outline);
      }
      .icon {
        font-size: 22px;
        line-height: 0;
        color: var(--ftl-line);
      }
      :host([kind='scrap']) .icon {
        color: #e8c66a;
      }
      :host([kind='fuel']) .icon {
        color: #f0904a;
      }
      :host([kind='missiles']) .icon {
        color: #e86a5a;
      }
      :host([kind='drones']) .icon {
        color: #8ccfe8;
      }
      .text {
        display: flex;
        flex-direction: column;
      }
      .num {
        font-family: var(--ftl-font-mono);
        font-size: 1.6em;
        line-height: 0.9;
        font-variant-numeric: tabular-nums;
      }
      .cap {
        font-size: 0.75em;
        color: var(--ftl-text-dim);
      }
      :host([data-low]) {
        border-color: var(--ftl-red);
      }
      :host([data-low]) .num,
      :host([data-low]) .icon {
        color: var(--ftl-red);
        animation: blink 1s steps(2, start) infinite;
      }
      @keyframes blink {
        to {
          visibility: hidden;
        }
      }
      @media (prefers-reduced-motion: reduce) {
        :host([data-low]) .num,
        :host([data-low]) .icon {
          animation: none;
        }
      }
    `
		];
	}
	updated() {
		let e = this.low !== void 0 && this.value <= this.low;
		this.toggleAttribute("data-low", e);
	}
	render() {
		return k`
      <span class="icon"><slot name="icon">${this.kind && this.kind in U ? U[this.kind] : M}</slot></span>
      <span class="text" role="status" aria-label=${`${this.label || this.kind || "resource"}: ${this.value}`}>
        <span class="num">${this.value}</span>
        ${this.label ? k`<span class="cap label">${this.label}</span>` : M}
      </span>
    `;
	}
}, Je = class extends V {
	static {
		this.properties = {
			layers: { type: Number },
			value: { type: Number },
			charge: { type: Number },
			label: { type: String }
		};
	}
	constructor() {
		super(), this.layers = 4, this.value = 0, this.charge = 0, this.label = "Shields";
	}
	static {
		this.styles = [W, o`
      :host {
        display: inline-block;
        --_size: 26px;
      }
      .row {
        display: flex;
        gap: 5px;
      }
      .pip {
        position: relative;
        width: var(--_size);
        height: calc(var(--_size) * 0.62);
        border-radius: 50% / 60%;
        border: 2px solid var(--ftl-line-dim);
        background: var(--ftl-surface-sunken);
        box-shadow: 0 0 0 1px var(--ftl-outline);
        overflow: hidden;
      }
      .pip.on {
        border-color: var(--ftl-blue);
        background: radial-gradient(circle at 40% 35%, #c9ecff 0 12%, var(--ftl-blue) 45%, #1677c4 100%);
        box-shadow:
          0 0 0 1px var(--ftl-outline),
          0 0 10px var(--ftl-blue-glow);
      }
      .pip .charge {
        position: absolute;
        inset: 0 auto 0 0;
        background: rgb(69 182 255 / 0.45);
        transition: width 200ms linear;
      }
    `];
	}
	render() {
		let e = Math.max(0, this.layers), t = q(this.value, 0, e), n = q(this.charge, 0, 1);
		return k`<div
      class="row"
      role="meter"
      aria-label=${this.label}
      aria-valuemin="0"
      aria-valuemax=${e}
      aria-valuenow=${t}
    >
      ${Array.from({ length: e }, (e, r) => r < t ? k`<div class="pip on" part="layer"></div>` : r === t && n > 0 ? k`<div class="pip" part="layer"><div class="charge" style=${Y({ width: `${n * 100}%` })}></div></div>` : k`<div class="pip" part="layer"></div>`)}
    </div>`;
	}
}, Ye = class extends V {
	static {
		this.properties = {
			density: { type: Number },
			speed: { type: Number },
			nebula: { type: String },
			seed: { type: Number }
		};
	}
	constructor() {
		super(), this._stars = [], this._raf = 0, this._last = 0, this._w = 0, this._h = 0, this._reduced = window.matchMedia("(prefers-reduced-motion: reduce)"), this._draw = (e) => {
			let t = this.renderRoot.querySelector("canvas"), n = t?.getContext("2d");
			if (!t || !n) return;
			let r = this._last ? Math.min(.1, (e - this._last) / 1e3) : 0;
			this._last = e;
			let i = this.speed > 0 && !this._reduced.matches;
			n.clearRect(0, 0, this._w, this._h);
			for (let t of this._stars) {
				i && (t.x -= this.speed * (.15 + t.z) * r, t.x < -2 && (t.x += this._w + 4));
				let a = t.z > .75 ? 2 : 1, o = i ? .75 + .25 * Math.sin(e / 600 + t.tw) : 1, s = (.25 + t.z * .75) * o;
				n.fillStyle = t.z > .9 ? `rgba(200,225,255,${s})` : `rgba(255,255,255,${s})`, n.fillRect(Math.round(t.x), Math.round(t.y), a, a);
			}
			i && (this._raf = requestAnimationFrame(this._draw));
		}, this._resize = () => {
			let e = this.renderRoot.querySelector("canvas");
			if (!e) return;
			let t = this.getBoundingClientRect();
			this._w = Math.max(1, Math.round(t.width)), this._h = Math.max(1, Math.round(t.height)), e.width = this._w, e.height = this._h, this._build(), this._restart();
		}, this._restart = () => {
			cancelAnimationFrame(this._raf), this._last = 0, this._raf = requestAnimationFrame(this._draw);
		}, this.density = 1.6, this.speed = 8, this.nebula = "var(--ftl-purple)", this.seed = 7;
	}
	static {
		this.styles = [W, o`
      :host {
        display: block;
        position: relative;
        overflow: hidden;
        background: var(--ftl-space);
        isolation: isolate;
      }
      canvas {
        position: absolute;
        inset: 0;
        width: 100%;
        height: 100%;
        z-index: -2;
        image-rendering: pixelated;
      }
      .nebula {
        position: absolute;
        inset: -20%;
        z-index: -1;
        pointer-events: none;
        background:
          radial-gradient(ellipse 45% 35% at 72% 30%, color-mix(in srgb, var(--_neb) 34%, transparent), transparent 70%),
          radial-gradient(ellipse 35% 30% at 20% 75%, color-mix(in srgb, var(--_neb) 22%, transparent), transparent 70%);
        filter: blur(20px);
        mix-blend-mode: screen;
      }
      .content {
        position: relative;
      }
    `];
	}
	_rng(e) {
		let t = e >>> 0 || 1;
		return () => (t ^= t << 13, t ^= t >>> 17, t ^= t << 5, (t >>> 0) % 1e5 / 1e5);
	}
	_build() {
		let e = this._rng(this.seed), t = Math.round(this._w * this._h / 1e4 * this.density);
		this._stars = Array.from({ length: t }, () => ({
			x: e() * this._w,
			y: e() * this._h,
			z: e() ** 2.2,
			tw: e() * Math.PI * 2
		}));
	}
	firstUpdated() {
		this._ro = new ResizeObserver(this._resize), this._ro.observe(this), this._reduced.addEventListener("change", this._restart);
	}
	updated(e) {
		(e.has("density") || e.has("seed")) && this._w && this._build(), this._w && this._restart();
	}
	disconnectedCallback() {
		super.disconnectedCallback(), cancelAnimationFrame(this._raf), this._ro?.disconnect(), this._reduced.removeEventListener("change", this._restart);
	}
	connectedCallback() {
		super.connectedCallback(), this.hasUpdated && (this._ro?.observe(this), this._reduced.addEventListener("change", this._restart));
	}
	render() {
		return k`
      <canvas aria-hidden="true"></canvas>
      <div class="nebula" style=${Y({ "--_neb": this.nebula === "none" ? "transparent" : this.nebula })} ?hidden=${this.nebula === "none"}></div>
      <div class="content"><slot></slot></div>
    `;
	}
}, Xe = class extends V {
	static {
		this.properties = {
			panel: {
				type: String,
				reflect: !0
			},
			active: {
				type: Boolean,
				reflect: !0
			},
			disabled: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this.panel = "", this.active = !1, this.disabled = !1;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: block;
        flex: none;
        outline: none;
      }
      .tab {
        display: block;
        cursor: pointer;
        user-select: none;
        padding: 7px 18px 5px;
        font-size: 1.3em;
        color: var(--ftl-text);
        background: var(--ftl-surface-raised);
        border: var(--ftl-border-width) solid var(--ftl-line-dim);
        border-bottom: none;
        border-radius: var(--ftl-radius) var(--ftl-radius) 0 0;
        box-shadow: 0 0 0 2px var(--ftl-outline);
        /* Inactive tabs rest above the panel's top line (plus its black
           outline) so the line stays continuous beneath them. */
        margin-bottom: calc(var(--ftl-border-width) + 2px);
        /* Drop the outline along the bottom edge; keep room for focus rings. */
        clip-path: inset(-6px -6px 0 -6px);
        transition:
          color var(--ftl-duration),
          border-color var(--ftl-duration);
      }
      :host(:not([active]):not([disabled]):hover) .tab {
        color: var(--ftl-accent);
        border-color: var(--ftl-accent);
      }
      :host([active]) .tab {
        /* The active tab drops onto the line and fuses with it. */
        margin-bottom: 0;
        padding-top: 9px;
        background: var(--ftl-line);
        border-color: var(--ftl-line);
        color: var(--ftl-text-invert);
      }
      :host(:focus-visible) .tab {
        outline: 2px solid var(--ftl-accent);
        outline-offset: 2px;
      }
      :host([disabled]) .tab {
        cursor: not-allowed;
        color: var(--ftl-text-dim);
        border-color: var(--ftl-line-dim);
      }
    `
		];
	}
	connectedCallback() {
		super.connectedCallback(), this.setAttribute("role", "tab"), this.slot ||= "nav";
	}
	updated() {
		this.setAttribute("aria-selected", String(this.active)), this.setAttribute("aria-disabled", String(this.disabled)), this.tabIndex = this.active && !this.disabled ? 0 : -1;
	}
	render() {
		return k`<span class="tab label"><slot></slot></span>`;
	}
}, Ze = class extends V {
	static {
		this.properties = {
			name: {
				type: String,
				reflect: !0
			},
			active: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	constructor() {
		super(), this.name = "", this.active = !1;
	}
	static {
		this.styles = [W, o`
      :host {
        display: none;
      }
      :host([active]) {
        display: block;
      }
    `];
	}
	connectedCallback() {
		super.connectedCallback(), this.setAttribute("role", "tabpanel");
	}
	render() {
		return k`<slot></slot>`;
	}
}, Qe = class e extends V {
	static {
		this.properties = {
			value: {
				type: String,
				reflect: !0
			},
			sticky: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	static {
		this._uid = 0;
	}
	constructor() {
		super(), this._uid = ++e._uid, this._onSlotChange = () => {
			this.value ||= this._defaultValue(), this._sync();
		}, this._sync = () => {
			let e = this._tabs;
			e.forEach((e, t) => {
				e.active = e.panel === this.value, e.id ||= `ftl-tabs-${this._uid}-tab-${t}`;
			}), this._panels.forEach((t) => {
				t.active = t.name === this.value;
				let n = e.find((e) => e.panel === t.name);
				n && (t.setAttribute("aria-labelledby", n.id), t.id ||= `${n.id}-panel`, n.setAttribute("aria-controls", t.id));
			});
		}, this.value = "", this.sticky = !1;
	}
	static {
		this.styles = [
			W,
			G,
			o`
      :host {
        display: block;
      }
      nav {
        display: flex;
        align-items: flex-end;
        gap: 6px;
        /* Narrow screens scroll the strip instead of wrapping, so the
           active tab always stays attached to the panel. */
        overflow-x: auto;
        scrollbar-width: none;
        padding: 6px 10px 0;
        position: relative;
        z-index: 1;
        margin-bottom: calc(var(--ftl-border-width) * -1);
      }
      .frame {
        padding: var(--ftl-pad);
        border-top-left-radius: var(--ftl-radius);
      }
      /* A sticky strip draws the frame's top line itself, so the line stays
         under the tabs after the frame's own edge has scrolled away. At rest
         it lies exactly over that edge, which is squared off to match. */
      :host([sticky]) nav {
        position: sticky;
        top: var(--ftl-tabs-sticky-top, 0px);
        z-index: 2;
        background: var(--ftl-tabs-sticky-background, var(--ftl-space));
        border-bottom: var(--ftl-border-width) solid var(--ftl-line);
      }
      :host([sticky]) .frame {
        border-top-left-radius: 0;
        border-top-right-radius: 0;
      }
    `
		];
	}
	get _tabs() {
		return [...this.querySelectorAll(":scope > ftl-tab")];
	}
	get _panels() {
		return [...this.querySelectorAll(":scope > ftl-tab-panel")];
	}
	_defaultValue() {
		return this._tabs.find((e) => !e.hasAttribute("disabled"))?.getAttribute("panel") ?? "";
	}
	willUpdate() {
		this.value ||= this._defaultValue();
	}
	show(e) {
		e !== this.value && (this.value = e, this.dispatchEvent(new CustomEvent("ftl-tab-show", {
			detail: { name: e },
			bubbles: !0,
			composed: !0
		})));
	}
	_onClick(e) {
		let t = e.target.closest("ftl-tab");
		t && !t.disabled && this.show(t.panel);
	}
	_onKey(e) {
		let t = this._tabs.filter((e) => !e.disabled), n = t.findIndex((e) => e.active), r;
		e.key === "ArrowRight" ? r = t[(n + 1) % t.length] : e.key === "ArrowLeft" ? r = t[(n - 1 + t.length) % t.length] : e.key === "Home" ? r = t[0] : e.key === "End" && (r = t[t.length - 1]), r && (e.preventDefault(), this.show(r.panel), r.focus());
	}
	updated() {
		this._sync();
	}
	render() {
		return k`
      <nav role="tablist" @click=${this._onClick} @keydown=${this._onKey}>
        <slot name="nav" @slotchange=${this._onSlotChange}></slot>
      </nav>
      <div class="frame"><slot @slotchange=${this._onSlotChange}></slot></div>
    `;
	}
}, $e = class e extends V {
	static {
		this.properties = {
			content: { type: String },
			heading: { type: String },
			placement: {
				type: String,
				reflect: !0
			},
			open: {
				type: Boolean,
				reflect: !0
			}
		};
	}
	static {
		this._uid = 0;
	}
	constructor() {
		super(), this._id = `ftl-tip-${++e._uid}`, this._show = () => this.open = !0, this._hide = () => this.open = !1, this._key = (e) => {
			e.key === "Escape" && this._hide();
		}, this.content = "", this.heading = "", this.placement = "top", this.open = !1;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        position: relative;
        display: inline-block;
      }
      .tip {
        position: absolute;
        z-index: 1000;
        width: max-content;
        max-width: 280px;
        padding: 8px 12px;
        background: var(--ftl-surface);
        border: 2px solid var(--ftl-line);
        border-radius: var(--ftl-radius-sm);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          0 6px 14px rgb(0 0 0 / 0.6);
        font-size: 0.9em;
        line-height: 1.35;
        pointer-events: none;
        opacity: 0;
        visibility: hidden;
        transition:
          opacity var(--ftl-duration),
          visibility var(--ftl-duration);
      }
      :host([open]) .tip {
        opacity: 1;
        visibility: visible;
      }
      :host([placement='top']) .tip {
        bottom: calc(100% + 10px);
        left: 50%;
        translate: -50% 0;
      }
      :host([placement='bottom']) .tip {
        top: calc(100% + 10px);
        left: 50%;
        translate: -50% 0;
      }
      :host([placement='left']) .tip {
        right: calc(100% + 10px);
        top: 50%;
        translate: 0 -50%;
      }
      :host([placement='right']) .tip {
        left: calc(100% + 10px);
        top: 50%;
        translate: 0 -50%;
      }
      .heading {
        display: block;
        color: var(--ftl-accent);
        font-size: 1.15em;
        margin-bottom: 3px;
      }
      .heading:empty {
        display: none;
      }
    `
		];
	}
	connectedCallback() {
		super.connectedCallback(), this.addEventListener("mouseenter", this._show), this.addEventListener("mouseleave", this._hide), this.addEventListener("focusin", this._show), this.addEventListener("focusout", this._hide), this.addEventListener("keydown", this._key);
	}
	disconnectedCallback() {
		super.disconnectedCallback(), this.removeEventListener("mouseenter", this._show), this.removeEventListener("mouseleave", this._hide), this.removeEventListener("focusin", this._show), this.removeEventListener("focusout", this._hide), this.removeEventListener("keydown", this._key);
	}
	_linkTrigger(e) {
		e.target.assignedElements()[0]?.setAttribute("aria-describedby", this._id);
	}
	render() {
		return k`
      <slot @slotchange=${this._linkTrigger}></slot>
      <div class="tip" role="tooltip" id=${this._id}>
        <span class="heading label"><slot name="heading">${this.heading}</slot></span>
        <slot name="content">${this.content}</slot>
      </div>
    `;
	}
}, et = class extends V {
	static {
		this.properties = {
			name: { type: String },
			power: { type: Number },
			powered: {
				type: Boolean,
				reflect: !0
			},
			charge: { type: Number },
			selected: {
				type: Boolean,
				reflect: !0
			},
			disabled: {
				type: Boolean,
				reflect: !0
			},
			_hasDetail: { state: !0 }
		};
	}
	constructor() {
		super(), this.name = "", this.power = 1, this.powered = !1, this.charge = 0, this.selected = !1, this.disabled = !1, this._hasDetail = !1;
	}
	static {
		this.styles = [
			W,
			K,
			o`
      :host {
        display: inline-block;
        min-width: 150px;
      }
      .card {
        all: unset;
        box-sizing: border-box;
        display: grid;
        grid-template-columns: auto 1fr;
        gap: 4px 10px;
        width: 100%;
        padding: 8px 10px 8px 8px;
        cursor: pointer;
        background: var(--ftl-surface-sunken);
        border: 2px solid var(--ftl-line-dim);
        border-radius: var(--ftl-radius-sm);
        box-shadow: 0 0 0 2px var(--ftl-outline);
        transition:
          border-color var(--ftl-duration),
          box-shadow var(--ftl-duration);
      }
      .card:focus-visible {
        outline: 2px solid var(--ftl-accent);
        outline-offset: 3px;
      }
      :host([powered]) .card {
        border-color: var(--ftl-line);
      }
      :host([data-ready]) .card {
        border-color: var(--ftl-green);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          0 0 10px var(--ftl-green-glow);
      }
      .card:hover,
      :host([selected]) .card {
        border-color: var(--ftl-accent);
        box-shadow:
          0 0 0 2px var(--ftl-outline),
          0 0 12px var(--ftl-accent-glow);
      }
      :host([disabled]) .card {
        cursor: not-allowed;
        opacity: 0.55;
        border-color: var(--ftl-line-dim);
        box-shadow: 0 0 0 2px var(--ftl-outline);
      }
      .pips {
        grid-row: span 2;
        display: flex;
        flex-direction: column-reverse;
        justify-content: flex-start;
        gap: 2px;
      }
      .pip {
        width: 14px;
        height: 7px;
        border: 2px solid var(--ftl-line-dim);
      }
      :host([powered]) .pip {
        background: var(--ftl-green);
        border-color: var(--ftl-green);
      }
      .name {
        font-size: 1.15em;
        color: var(--ftl-text-dim);
        align-self: end;
      }
      :host([powered]) .name {
        color: var(--ftl-text);
      }
      :host([selected]) .name {
        color: var(--ftl-accent);
      }
      .detail {
        grid-column: 2;
        font-size: 0.8em;
        color: var(--ftl-text-dim);
      }
      .detail.empty {
        display: none;
      }
      .charge {
        height: 5px;
        background: var(--ftl-unpowered);
        align-self: start;
      }
      .charge > div {
        height: 100%;
        background: var(--ftl-line);
        transition: width 120ms linear;
      }
      :host([data-ready]) .charge > div {
        background: var(--ftl-green);
      }
    `
		];
	}
	updated() {
		this.toggleAttribute("data-ready", this.powered && this.charge >= 1);
	}
	_toggle() {
		this.disabled || (this.selected = !this.selected, this.dispatchEvent(new CustomEvent("ftl-select", {
			detail: { selected: this.selected },
			bubbles: !0,
			composed: !0
		})));
	}
	render() {
		let e = this.powered ? q(this.charge, 0, 1) : 0, t = this.powered ? e >= 1 ? "ready" : `charging ${Math.round(e * 100)}%` : "unpowered";
		return k`<button
      class="card"
      aria-pressed=${this.selected ? "true" : "false"}
      aria-disabled=${this.disabled ? "true" : "false"}
      aria-label=${`${this.name}, ${t}`}
      @click=${this._toggle}
    >
      <div class="pips">${Array.from({ length: Math.max(1, this.power) }, () => k`<div class="pip"></div>`)}</div>
      <div class="name label">${this.name}</div>
      <div class="charge"><div style=${Y({ width: `${e * 100}%` })}></div></div>
      <div class="detail ${this._hasDetail ? "" : "empty"}">
        <slot
          @slotchange=${(e) => this._hasDetail = e.target.assignedNodes({ flatten: !0 }).some((e) => e.nodeType === 1 || e.textContent?.trim())}
        ></slot>
      </div>
    </button>`;
	}
}, tt = {
	"ftl-alert": De,
	"ftl-badge": Oe,
	"ftl-bar": je,
	"ftl-button": Me,
	"ftl-checkbox": Ve,
	"ftl-choice": Ne,
	"ftl-choice-list": Pe,
	"ftl-crew": Fe,
	"ftl-dialog": Ie,
	"ftl-icon": We,
	"ftl-input": Ue,
	"ftl-panel": Ge,
	"ftl-power": Ke,
	"ftl-resource": qe,
	"ftl-shields": Je,
	"ftl-slider": He,
	"ftl-starfield": Ye,
	"ftl-tab": Xe,
	"ftl-tab-panel": Ze,
	"ftl-tabs": Qe,
	"ftl-toggle": $,
	"ftl-tooltip": $e,
	"ftl-weapon": et
};
function nt() {
	if (typeof document > "u") return;
	let e = "__ftluiTokens", t = window;
	if (t[e]) return;
	let n = new CSSStyleSheet();
	n.replaceSync(":root{--ftl-font-display:\"Jersey 10\", \"Oswald\", Impact, \"Arial Narrow\", sans-serif;--ftl-font-body:\"Pixelify Sans\", \"Trebuchet MS\", system-ui, sans-serif;--ftl-font-mono:\"VT323\", ui-monospace, \"SF Mono\", Menlo, monospace;--ftl-text-size:17px;--ftl-label-tracking:.08em;--ftl-space:#06080d;--ftl-surface:#1a1e25;--ftl-surface-raised:#252a32;--ftl-surface-sunken:#0f1217;--ftl-surface-event:#16232f;--ftl-overlay:#020408b8;--ftl-line:#dde4e6;--ftl-line-dim:#5f6870;--ftl-outline:#000;--ftl-border-width:3px;--ftl-radius:7px;--ftl-radius-sm:4px;--ftl-text:#f0f3f4;--ftl-text-dim:#98a2aa;--ftl-text-invert:#0e1116;--ftl-accent:#ffc21a;--ftl-accent-glow:#ffc21a59;--ftl-green:#79ee55;--ftl-green-glow:#79ee5559;--ftl-yellow:#f3d33b;--ftl-red:#f43;--ftl-red-glow:#f436;--ftl-blue:#45b6ff;--ftl-blue-glow:#45b6ff66;--ftl-ion:#8be0ff;--ftl-purple:#a066e0;--ftl-unpowered:#3a4047;--ftl-gap:12px;--ftl-pad:16px;--ftl-duration:.12s}[data-ftl-theme=nebula]{--ftl-surface:#1c1726;--ftl-surface-raised:#282036;--ftl-surface-sunken:#110d18;--ftl-surface-event:#221a33;--ftl-line:#e4dcf0;--ftl-accent:#ff9de2;--ftl-accent-glow:#ff9de259}[data-ftl-theme=crimson]{--ftl-surface:#241819;--ftl-surface-raised:#312122;--ftl-surface-sunken:#160e0f;--ftl-surface-event:#2c1719;--ftl-line:#efdcd9;--ftl-accent:#ff8a3d;--ftl-accent-glow:#ff8a3d59}[data-ftl-theme=verdant]{--ftl-surface:#142019;--ftl-surface-raised:#1d2c23;--ftl-surface-sunken:#0b130e;--ftl-surface-event:#13261d;--ftl-line:#d8ecdf;--ftl-accent:#b6ff4a;--ftl-accent-glow:#b6ff4a59}[data-ftl-theme=ion]{--ftl-surface:#121b26;--ftl-surface-raised:#1a2735;--ftl-surface-sunken:#0a1018;--ftl-surface-event:#102236;--ftl-line:#d6e9f5;--ftl-accent:#7fe3ff;--ftl-accent-glow:#7fe3ff59}"), document.adoptedStyleSheets = [n, ...document.adoptedStyleSheets], t[e] = n;
}
nt();
for (let [e, t] of Object.entries(tt)) customElements.get(e) || customElements.define(e, t);
export { De as FtlAlert, Oe as FtlBadge, je as FtlBar, Me as FtlButton, Ve as FtlCheckbox, Ne as FtlChoice, Pe as FtlChoiceList, Fe as FtlCrew, Ie as FtlDialog, We as FtlIcon, Ue as FtlInput, Ge as FtlPanel, Ke as FtlPower, qe as FtlResource, Je as FtlShields, He as FtlSlider, Ye as FtlStarfield, Xe as FtlTab, Ze as FtlTabPanel, Qe as FtlTabs, $ as FtlToggle, $e as FtlTooltip, et as FtlWeapon, U as icons };
