// Content and navigation work without JavaScript. Clipboard access is optional.
export function initializeCopyButtons(root, clipboard) {
  if (!clipboard?.writeText) {
    return;
  }
  for (const button of root.querySelectorAll('[data-copy]')) {
    const code = root.getElementById(button.dataset.copy);
    if (!code) {
      continue;
    }
    button.hidden = false;
    button.addEventListener('click', async () => {
      button.disabled = true;
      try {
        await clipboard.writeText(code.textContent);
        button.textContent = 'Copied';
      } catch {
        button.textContent = 'Select and copy the code below';
      } finally {
        button.disabled = false;
      }
    });
  }
}

initializeCopyButtons(document, navigator.clipboard);
