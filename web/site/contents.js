// Native anchor navigation remains available without JavaScript.
export function initializeContents(root, view) {
  const navigation = root.querySelector('nav[aria-label="On this page"]');
  if (!navigation) {
    return;
  }
  const entries = [...navigation.querySelectorAll('a[href^="#"]')]
    .map((link) => ({ link, section: root.getElementById(link.hash.slice(1)) }))
    .filter(({ section }) => section);
  if (!entries.length) {
    return;
  }

  let frame;
  function update() {
    frame = undefined;
    const visible = entries.filter(
      ({ link, section }) => !link.hidden && !section.closest('[hidden]'),
    );
    let current = visible[0];
    for (const entry of visible) {
      if (entry.section.getBoundingClientRect().top <= view.innerHeight / 4) {
        current = entry;
      }
    }
    // Short final sections may never reach the reading line above the footer.
    if (
      view.scrollY > 0 &&
      view.scrollY + view.innerHeight >= root.documentElement.scrollHeight - 1
    ) {
      current = visible.at(-1);
    }
    for (const { link } of entries) {
      if (link === current?.link) {
        link.setAttribute('aria-current', 'location');
      } else {
        link.removeAttribute('aria-current');
      }
    }
  }

  function schedule() {
    if (frame === undefined) {
      frame = view.requestAnimationFrame(update);
    }
  }

  update();
  const events = ['scroll', 'resize', 'hashchange', 'load'];
  for (const event of events) {
    view.addEventListener(event, schedule, { passive: true });
  }
  const observer = new view.MutationObserver(schedule);
  observer.observe(root.documentElement, {
    subtree: true,
    attributes: true,
    attributeFilter: ['hidden'],
  });
  return () => {
    for (const event of events) {
      view.removeEventListener(event, schedule);
    }
    observer.disconnect();
    if (frame !== undefined) {
      view.cancelAnimationFrame(frame);
    }
  };
}

initializeContents(document, window);
