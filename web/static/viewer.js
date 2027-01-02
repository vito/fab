import { rememberPopupClick } from './repeat-click.js';

// Keep the modal outside Elm's tree. The nodes give us landing positions,
// but the sources and captions must survive polling replacing a revision.
document.addEventListener('click', event => {
  const button = event.target.closest('.private-thumb');
  // A composer can remove its preview synchronously before we hear the click.
  if (!button?.isConnected || button.closest('.chat-composer')) return;
  event.preventDefault();
  const series = Array.from(button.parentElement.querySelectorAll('.private-thumb img'),
    thumb => ({ thumb, src: thumb.src, caption: thumb.alt }));
  inspect(series, series.findIndex(item => button.contains(item.thumb)));
});

function contain(rect, width, height, maxScale = Infinity) {
  const scale = Math.min(maxScale, rect.width / width, rect.height / height);
  return {
    scale,
    x: rect.left + (rect.width - width * scale) / 2,
    y: rect.top + (rect.height - height * scale) / 2,
  };
}

function transform({ x, y, scale }) {
  return `translate(${x}px, ${y}px) scale(${scale})`;
}

function inspect(series, initial) {
  const dialog = document.createElement('dialog');
  dialog.className = 'private-viewer';
  dialog.setAttribute('aria-label', 'Image viewer');
  dialog.innerHTML = `
    <img draggable="false" hidden>
    <div class="viewer-tools">
      <button aria-label="Previous" title="Previous (←)">
        <svg viewBox="0 0 24 24"><path d="m15 18-6-6 6-6"/></svg>
      </button>
      <span aria-live="polite"></span>
      <button aria-label="Next" title="Next (→)">
        <svg viewBox="0 0 24 24"><path d="m9 18 6-6-6-6"/></svg>
      </button>
      <button class="viewer-zoom">
        <span></span>
        <svg viewBox="0 0 24 24"><circle cx="10.5" cy="10.5" r="7.5"/><path d="m16 16 5 5M7.5 10.5h6"/><path d="M10.5 7.5v6"/></svg>
      </button>
      <button aria-label="Close" title="Close (Esc)" autofocus>
        <svg viewBox="0 0 24 24"><path d="m6 6 12 12M18 6 6 18"/></svg>
      </button>
    </div>
    <div class="viewer-area"></div>
    <p aria-live="polite"></p>`;
  const image = dialog.querySelector('img');
  const area = dialog.querySelector('.viewer-area');
  const caption = dialog.querySelector('p');
  // Stack invisible copies in the caption row so its height tracks the
  // longest wrapped caption, not which alternative happens to be visible.
  for (const item of series) {
    if (!item.caption) continue;
    const reserve = document.createElement('div');
    reserve.className = 'viewer-reserve';
    reserve.inert = true;
    reserve.textContent = item.caption;
    dialog.append(reserve);
  }
  const counter = dialog.querySelector('span');
  const [previous, next, zoom, close] = dialog.querySelectorAll('button');
  const percent = zoom.querySelector('span');
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  let index, fit, view, width, height, idle, motion;
  let closing = false;

  function wake() {
    dialog.classList.remove('quiet');
    clearTimeout(idle);
    idle = setTimeout(() => dialog.classList.add('quiet'), 1500);
  }

  function render(target, animate = false) {
    const from = animate && getComputedStyle(image).transform;
    motion?.cancel();
    motion = null;
    view = target;
    image.style.transform = transform(view);
    image.style.imageRendering = view.scale >= 2 ? 'pixelated' : 'auto';
    if (animate && !reduced.matches) {
      motion = image.animate([{ transform: from }, { transform: transform(view) }], {
        duration: 220, easing: 'cubic-bezier(.2,.75,.25,1)',
      });
    }
    const inspecting = view.scale > fit.scale;
    dialog.classList.toggle('inspecting', inspecting);
    const label = inspecting ? 'Fit (0)' : 'Zoom in (+)';
    zoom.title = `${label} · Actual size (1) · Pan (Shift + arrows)`;
    zoom.setAttribute('aria-label', label);
    percent.textContent = `${Math.round(view.scale * 100)}%`;
  }

  // During a transition view is the destination, not what the user sees.
  function visibleView() {
    if (!fit) return null;
    if (!motion || motion.playState === 'finished') return view;
    const rect = image.getBoundingClientRect();
    return { x: rect.left, y: rect.top, scale: rect.width / width };
  }

  // Coordinates are viewport CSS pixels. Keep the same source pixel under
  // the pointer (or between the fingers), even as the midpoint moves.
  function move(scale, anchor, point = anchor, {from = view, animate = false} = {}) {
    if (!fit || closing) return;
    if (scale <= fit.scale) return render(fit, animate);
    scale = Math.min(scale, Math.max(8, fit.scale * 6));
    const ratio = scale / from.scale;
    // Leave room to bring an edge out from under the controls, without
    // letting a drag strand the entire image offscreen.
    function bound(offset, origin, size, screen) {
      const slack = screen * Math.min(.25, scale / fit.scale - 1);
      const min = origin - size * (scale - fit.scale) - slack;
      return Math.max(min, Math.min(origin + slack, offset));
    }
    render({
      scale,
      x: bound(point.x - (anchor.x - from.x) * ratio, fit.x, width, innerWidth),
      y: bound(point.y - (anchor.y - from.y) * ratio, fit.y, height, innerHeight),
    }, animate);
  }

  function toggle(point) {
    if (!fit) return;
    // Land on whole pixel multiples for text. Wheel and pinch stay continuous.
    const scale = view.scale > fit.scale ? fit.scale : Math.ceil(fit.scale * 2);
    move(scale, point, point, {from: visibleView(), animate: true});
    wake();
  }

  // Fit never enlarges a crop beyond its native CSS pixel dimensions.
  const fittedView = () => contain(area.getBoundingClientRect(), width, height, 1);

  function layout() {
    if (!fit || closing) return;
    const resized = fittedView();
    if (resized.x === fit.x && resized.y === fit.y && resized.scale === fit.scale) return;
    const fitted = view === fit;
    fit = resized;
    if (fitted || view.scale <= fit.scale) render(fit);
    else move(view.scale, center());
  }

  function show(i) {
    if (closing) return;
    const opening = index === undefined;
    index = (i + series.length) % series.length;
    const { src, thumb, caption: text } = series[index];
    counter.textContent = `${index + 1} / ${series.length}`;
    caption.textContent = text;
    wake();
    image.hidden = true;
    const inspecting = dialog.classList.contains('inspecting');
    fit = null;
    resetPinch();
    image.alt = text;
    image.onload = () => {
      if (closing) return;
      // Preserve the crop for before/after comparisons, not unrelated sizes.
      const sameSize = width === image.naturalWidth && height === image.naturalHeight;
      width = image.naturalWidth;
      height = image.naturalHeight;
      fit = fittedView();
      image.hidden = false;
      if (opening) render(contain(thumb.getBoundingClientRect(), width, height));
      render(inspecting && sameSize && view.scale > fit.scale ? view : fit, opening);
    };
    image.onerror = () => {
      dialog.classList.remove('inspecting');
      caption.textContent = `Image unavailable. ${text}`;
    };
    image.src = src;
  }

  function dismiss() {
    if (closing) return;
    closing = true;
    dialog.classList.add('closing');
    resize.disconnect();
    clearTimeout(idle);
    const { thumb, src } = series[index];
    const current = thumb.isConnected && thumb.src === src;
    const landing = current ? thumb : series[initial].thumb;
    const gallery = landing.closest('.private-gallery');
    if (gallery && landing.isConnected) {
      const rect = landing.getBoundingClientRect();
      const bounds = gallery.getBoundingClientRect();
      if (rect.left < bounds.left || rect.right > bounds.right) {
        gallery.scrollLeft += rect.left - bounds.left - (bounds.width - rect.width) / 2;
      }
    }
    function finish() {
      dialog.close();
      dialog.remove();
      landing.closest('button')?.focus({preventScroll: true});
    }
    const rect = landing.getBoundingClientRect();
    if (!fit || reduced.matches || !rect.width || rect.bottom < 0 || rect.top > innerHeight) return finish();
    const target = contain(rect, width, height);
    image.animate([{ transform: getComputedStyle(image).transform }, { transform: transform(target) }], {
      duration: 190, easing: 'cubic-bezier(.4,0,.3,1)', fill: 'forwards',
    }).onfinish = finish;
  }

  if (series.length === 1) {
    previous.hidden = next.hidden = counter.hidden = true;
    previous.disabled = next.disabled = true;
  }
  previous.onclick = () => show(index - 1);
  next.onclick = () => show(index + 1);
  const center = () => ({ x: innerWidth / 2, y: innerHeight / 2 });
  zoom.onclick = () => toggle(center());
  close.onclick = dismiss;
  // A second touch can outlive the closing dialog. Don't let the browser
  // synthesize a click on the control exposed beneath it.
  dialog.addEventListener('touchstart', event => {
    if (closing) event.preventDefault();
  }, { passive: false });
  dialog.oncancel = event => {
    event.preventDefault();
    dismiss();
  };
  dialog.onkeydown = event => {
    if (event.ctrlKey || event.metaKey || event.altKey || closing) return;
    wake();
    if (fit && event.shiftKey && event.key.startsWith('Arrow')) {
      const point = center();
      const dx = event.key === 'ArrowLeft' ? 80 : event.key === 'ArrowRight' ? -80 : 0;
      const dy = event.key === 'ArrowUp' ? 80 : event.key === 'ArrowDown' ? -80 : 0;
      move(view.scale, point, { x: point.x + dx, y: point.y + dy });
      event.preventDefault();
      return;
    }
    if (!fit && !event.key.startsWith('Arrow')) return;
    switch (event.key) {
      case 'ArrowLeft': previous.click(); break;
      case 'ArrowRight': next.click(); break;
      case '+': case '=': move(view.scale * 1.4, center()); break;
      case '-': move(view.scale / 1.4, center()); break;
      case '1': move(1, center()); break;
      case '0': move(0, center()); break;
      default: return;
    }
    event.preventDefault();
  };
  const resetPinch = gestures(dialog, {
    wake,
    tap: (start, click) => {
      if (start.target === image) return toggle(start);
      rememberPopupClick(click);
      dismiss();
    },
    swipe: dx => {
      if (fit && view === fit) (dx < 0 ? next : previous).click();
    },
    visibleView,
    adjust: (factor, anchor, point, from = visibleView()) => {
      if (fit) move(from.scale * factor, anchor, point, {from});
    },
  });

  const resize = new ResizeObserver(layout);
  document.body.append(dialog);
  dialog.showModal();
  show(initial);
  resize.observe(area);
}

// A one-finger drag is a possible swipe at fit, a pan otherwise. After a
// pinch the remaining finger can keep panning but cannot swipe or tap.
function gestures(dialog, { wake, tap, swipe, visibleView, adjust }) {
  const pointers = new Map();
  dialog.addEventListener('wheel', event => {
    if (event.target.matches('p') && event.target.scrollHeight > event.target.clientHeight) return;
    event.preventDefault();
    wake();
    const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? innerHeight : 1;
    const speed = event.ctrlKey ? .01 : .0025;
    adjust(Math.exp(-event.deltaY * unit * speed), event);
  }, { passive: false });

  // Safari sends trackpad pinches as gestures rather than Ctrl+wheel.
  let lastScale;
  dialog.addEventListener('gesturestart', event => {
    event.preventDefault();
    lastScale = 1;
  });
  dialog.addEventListener('gesturechange', event => {
    event.preventDefault();
    if (!pointers.size && lastScale && Number.isFinite(event.clientX)) {
      wake();
      adjust(event.scale / lastScale, { x: event.clientX, y: event.clientY });
    }
    lastScale = event.scale;
  });

  // Keep the modal in place through the click generated after touchend.
  // Removing it on pointerup can send that click to an answer underneath.
  let start, dragged, pinched, pendingTap;
  dialog.addEventListener('click', event => {
    if (!pendingTap || !event.detail) return;
    event.preventDefault();
    event.stopPropagation();
    tap(pendingTap, event);
    pendingTap = null;
  }, true);
  dialog.onpointerdown = event => {
    pendingTap = null;
    if (event.button !== 0 || event.target.closest('button, p')) return;
    wake();
    dialog.setPointerCapture(event.pointerId);
    pointers.set(event.pointerId, event);
    if (pointers.size === 1) {
      start = event;
      dragged = pinched = false;
    } else {
      pinched = true;
      resetPinch();
    }
  };
  const distance = (a, b) => Math.hypot(a.x - b.x, a.y - b.y);
  const midpoint = (a, b) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });
  // Each finger gets a separate pointermove. Derive every sample from the
  // same pair, so clamping a transient contraction at fit can't add zoom.
  let pinch;
  function resetPinch() {
    if (pointers.size !== 2) return;
    const [a, b] = pointers.values();
    pinch = { span: Math.max(1, distance(a, b)), center: midpoint(a, b) };
  }
  dialog.onpointermove = event => {
    const last = pointers.get(event.pointerId);
    if (!last) return wake();
    pointers.set(event.pointerId, event);
    if (pointers.size > 2) return;
    if (pointers.size === 2) {
      // The image can load or keep animating between touchdown and motion.
      // Sample it once, when the first move can actually change the view.
      pinch.view ??= visibleView();
      if (!pinch.view) return;
      const [a, b] = pointers.values();
      adjust(distance(a, b) / pinch.span, pinch.center, midpoint(a, b), pinch.view);
    } else if (pinched || dragged || distance(start, event) > 5) {
      dialog.classList.add('dragging');
      adjust(1, dragged || pinched ? last : start, event);
      dragged = true;
    }
  };
  dialog.onpointerup = event => {
    if (!pointers.delete(event.pointerId)) return;
    if (pointers.size) return resetPinch();
    dialog.classList.remove('dragging');
    if (pinched) return;
    const dx = event.x - start.x;
    const dy = event.y - start.y;
    if (!dragged && distance(start, event) <= 5) {
      pendingTap = start;
    } else if (Math.abs(dx) > Math.max(48, 1.4 * Math.abs(dy))) {
      swipe(dx);
    }
  };
  dialog.onlostpointercapture = event => {
    if (pointers.delete(event.pointerId)) resetPinch();
    if (!pointers.size) dialog.classList.remove('dragging');
  };
  return resetPinch;
}
