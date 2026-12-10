// ut: gestures of the groups page: right click / long press runs an action
// directly (no menu), and "blank area" tells a click on a card's background
// from one on its buttons and node cards.
import { useEffect, useRef, useState, type MouseEvent, type PointerEvent } from "react";

const LONG_PRESS_DELAY = 500;
const LONG_PRESS_MOVE_LIMIT = 10;
const INTERACTIVE = "button, a, input, select, textarea, label, [role='menu'], [role='switch']";

export function isBlankTarget(event: { target: EventTarget | null; currentTarget: EventTarget }): boolean {
  const target = event.target;
  if (!(target instanceof Element) || !(event.currentTarget instanceof Element)) {
    return false;
  }
  const interactive = target.closest(INTERACTIVE);
  return interactive === null || !event.currentTarget.contains(interactive);
}

export function hasTextSelection(): boolean {
  const selection = window.getSelection();
  return selection !== null && !selection.isCollapsed && selection.toString() !== "";
}

// Handlers for an element: right click, or a long press on touch, calls action.
// accept filters the events (e.g. isBlankTarget); a rejected right click keeps
// the browser's own menu.
export function useSecondaryAction(action: () => void, accept?: (event: MouseEvent<HTMLElement>) => boolean) {
  const pressRef = useRef<{ timer: number; x: number; y: number } | null>(null);
  const firedByPressRef = useRef(false);
  const cancel = () => {
    if (pressRef.current !== null) {
      window.clearTimeout(pressRef.current.timer);
      pressRef.current = null;
    }
  };
  useEffect(
    () => () => {
      if (pressRef.current !== null) {
        window.clearTimeout(pressRef.current.timer);
      }
    },
    [],
  );
  return {
    onContextMenu: (event: MouseEvent<HTMLElement>) => {
      if (accept !== undefined && !accept(event)) {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      // Android also sends contextmenu for a long press: run the action once.
      const touch = pressRef.current !== null;
      cancel();
      if (firedByPressRef.current) {
        return;
      }
      if (touch) {
        firedByPressRef.current = true;
      }
      action();
    },
    onPointerDown: (event: PointerEvent<HTMLElement>) => {
      firedByPressRef.current = false;
      cancel();
      if (event.pointerType === "mouse" || (accept !== undefined && !accept(event))) {
        return;
      }
      const x = event.clientX;
      const y = event.clientY;
      pressRef.current = {
        x,
        y,
        timer: window.setTimeout(() => {
          pressRef.current = null;
          firedByPressRef.current = true;
          action();
        }, LONG_PRESS_DELAY),
      };
    },
    onPointerMove: (event: PointerEvent<HTMLElement>) => {
      const press = pressRef.current;
      if (
        press !== null &&
        (Math.abs(event.clientX - press.x) > LONG_PRESS_MOVE_LIMIT ||
          Math.abs(event.clientY - press.y) > LONG_PRESS_MOVE_LIMIT)
      ) {
        cancel();
      }
    },
    onPointerUp: cancel,
    onPointerCancel: cancel,
    // The click that ends a long press must not also select or toggle.
    onClickCapture: (event: MouseEvent<HTMLElement>) => {
      if (firedByPressRef.current) {
        firedByPressRef.current = false;
        event.preventDefault();
        event.stopPropagation();
      }
    },
  };
}

// URLTest returns at once and results arrive later through the groups stream:
// pending from start() until marker (the items' test times) changes, or timeout.
export function usePendingUntilChange(marker: string, timeoutMs: number): [boolean, () => void] {
  const [pending, setPending] = useState<string | null>(null);
  if (pending !== null && pending !== marker) {
    setPending(null);
  }
  useEffect(() => {
    if (pending === null) {
      return;
    }
    const timer = window.setTimeout(() => setPending(null), timeoutMs);
    return () => window.clearTimeout(timer);
  }, [pending, timeoutMs]);
  return [pending !== null, () => setPending(marker)];
}
