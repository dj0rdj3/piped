// Native dialogs retarget backdrop events to the dialog itself. Require both
// ends of the gesture outside, so text selections dragged out stay open.
export function createBackdropDismissal(close: () => void) {
  let pressedOutside = false;

  function isOutside(event: MouseEvent) {
    if (event.target !== event.currentTarget) {
      return false;
    }
    const bounds = (event.currentTarget as HTMLElement).getBoundingClientRect();
    return (
      event.clientX < bounds.left ||
      event.clientX > bounds.right ||
      event.clientY < bounds.top ||
      event.clientY > bounds.bottom
    );
  }

  return {
    pointerDown(event: PointerEvent) {
      pressedOutside = isOutside(event);
    },
    pointerCancel() {
      pressedOutside = false;
    },
    click(event: MouseEvent) {
      const dismiss = pressedOutside && isOutside(event);
      pressedOutside = false;
      if (dismiss) {
        close();
      }
    },
  };
}

// Backdrop wheel events target the dialog. Route them to its scrollable content
// while leaving descendant controls and browser zoom to their native handlers.
export function scrollDialogBackdrop(event: WheelEvent, content?: HTMLElement | null) {
  if (event.target !== event.currentTarget || event.ctrlKey || event.defaultPrevented) {
    return;
  }
  event.preventDefault();
  const target = content ?? (event.currentTarget as HTMLElement);
  const unit = event.deltaMode === 1 ? 16 : 1;
  target.scrollTop += event.deltaY * (event.deltaMode === 2 ? target.clientHeight : unit);
  target.scrollLeft += event.deltaX * (event.deltaMode === 2 ? target.clientWidth : unit);
}
