// Both installation methods remain readable without JavaScript.
export function initializeSetupTabs(root, view) {
  const tablist = root.querySelector('[data-setup-tabs]');
  if (!tablist) {
    return;
  }
  const tabs = [...tablist.querySelectorAll('[role="tab"]')];
  const panels = tabs.map((tab) => root.getElementById(tab.getAttribute('aria-controls')));
  if (!tabs.length || panels.some((panel) => !panel)) {
    return;
  }
  const contentsLinks = root.querySelectorAll('[data-setup-for]');

  function select(index) {
    tabs.forEach((tab, tabIndex) => {
      const selected = tabIndex === index;
      tab.setAttribute('aria-selected', String(selected));
      tab.tabIndex = selected ? 0 : -1;
      panels[tabIndex].hidden = !selected;
    });
    for (const link of contentsLinks) {
      link.hidden = link.dataset.setupFor !== panels[index].dataset.setupPanel;
    }
  }

  function activate(index) {
    select(index);
    view.history.replaceState(null, '', '#' + panels[index].id);
  }

  function followFragment() {
    const target = root.getElementById(view.location.hash.slice(1));
    const index = panels.findIndex((panel) => panel.contains(target));
    if (index !== -1) {
      select(index);
      target.scrollIntoView();
    }
  }

  tabs.forEach((tab, index) => {
    panels[index].setAttribute('role', 'tabpanel');
    panels[index].setAttribute('aria-labelledby', tab.id);
    panels[index].tabIndex = 0;
    tab.addEventListener('click', () => activate(index));
    tab.addEventListener('keydown', (event) => {
      let next;
      switch (event.key) {
        case 'ArrowRight':
          next = (index + 1) % tabs.length;
          break;
        case 'ArrowLeft':
          next = (index + tabs.length - 1) % tabs.length;
          break;
        case 'Home':
          next = 0;
          break;
        case 'End':
          next = tabs.length - 1;
          break;
        default:
          return;
      }
      event.preventDefault();
      activate(next);
      tabs[next].focus();
    });
  });

  select(0);
  tablist.hidden = false;
  followFragment();
  view.addEventListener('hashchange', followFragment);
  return () => view.removeEventListener('hashchange', followFragment);
}

initializeSetupTabs(document, window);
