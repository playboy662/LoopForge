import React, {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import TurnNavigator from "./TurnNavigator";
import {
  extractConversationTurns,
  findActiveTurnIndex,
} from "./turn-navigator.js";

const pageSize = 40;

export default function MessageHistory({
  messages,
  messageOffset = 0,
  renderMessage,
  scroll,
  follow,
  loading,
  earlier,
  live = null,
  busy = false,
  generation = null,
  children,
}) {
  const [limit, setLimit] = useState(pageSize);
  const [readingFrom, setReadingFrom] = useState(null);
  const anchor = useRef(null);
  const columnRef = useRef(null);
  const pendingJumpRef = useRef(null);
  const jumpLockRef = useRef(null);
  const lastScrollTopRef = useRef(0);
  const lastSizeRef = useRef(null);
  const measureFrameRef = useRef(0);
  const highlightTimerRef = useRef(null);
  const highlightedNodeRef = useRef(null);
  // Large Markdown turns cost more than short replies. Bound the initial
  // render only, leaving older messages and navigator targets addressable.
  const tailSize = useMemo(() => {
    if (limit !== pageSize || messages.length <= pageSize) return limit;
    let chars = 0;
    for (let n = 1; n <= pageSize; n++) {
      chars += messages.at(-n)?.content?.length || 0;
      if (chars >= 12000) return Math.max(8, n);
    }
    return limit;
  }, [messages, limit]);
  const tailStart = Math.max(0, messages.length - tailSize);
  // A recent transcript and the full history share absolute message indices.
  // Prepending older messages must not turn the current passage into another.
  const first = Math.max(0, Math.min((readingFrom ?? messageOffset + tailStart) - messageOffset, tailStart));

  const turns = useMemo(
    () => extractConversationTurns(messages, { live, busy, generation }),
    [messages, live, busy, generation],
  );
  const [activeTurnIndex, setActiveTurnIndex] = useState(() =>
    turns.length ? turns.length - 1 : -1,
  );

  useLayoutEffect(() => {
    follow.current = true;
  }, [follow]);

  const clearJumpLock = useCallback(() => {
    jumpLockRef.current = null;
  }, []);

  useEffect(
    () => () => {
      if (measureFrameRef.current) cancelAnimationFrame(measureFrameRef.current);
      if (highlightTimerRef.current) clearTimeout(highlightTimerRef.current);
      clearJumpLock();
      highlightedNodeRef.current?.classList.remove("is-turn-nav-target");
    },
    [clearJumpLock],
  );

  const measureActiveTurn = useCallback(() => {
    const scroller = scroll.current;
    if (!turns.length) {
      setActiveTurnIndex(-1);
      return;
    }
    const lock = jumpLockRef.current;
    if (lock) {
      setActiveTurnIndex(Math.min(lock.index, turns.length - 1));
      return;
    }
    clearJumpLock();
    if (!scroller) {
      setActiveTurnIndex(turns.length - 1);
      return;
    }
    const containerRect = scroller.getBoundingClientRect();
    const positions = new Map();
    for (const node of scroller.querySelectorAll("[data-message-index]")) {
      positions.set(Number(node.dataset.messageIndex) - messageOffset, {
        top: node.getBoundingClientRect().top - containerRect.top,
      });
    }
    const next = findActiveTurnIndex(turns, positions, {
      scrollTop: scroller.scrollTop,
      scrollHeight: scroller.scrollHeight,
      clientHeight: scroller.clientHeight,
    });
    setActiveTurnIndex((prev) => (prev === next ? prev : next));
  }, [scroll, turns, messageOffset, clearJumpLock]);

  const scheduleMeasure = useCallback(() => {
    if (measureFrameRef.current) return;
    measureFrameRef.current = requestAnimationFrame(() => {
      measureFrameRef.current = 0;
      measureActiveTurn();
    });
  }, [measureActiveTurn]);

  const followEnd = useCallback(() => {
    const scroller = scroll.current;
    if (!scroller?.clientHeight) return;
    if (follow.current && !jumpLockRef.current && !anchor.current) {
      scroller.scrollTop = scroller.scrollHeight;
    }
    lastScrollTopRef.current = scroller.scrollTop;
    lastSizeRef.current = { height: scroller.scrollHeight, client: scroller.clientHeight };
  }, [scroll, follow]);

  useLayoutEffect(() => {
    followEnd();
  }, [messages, loading, earlier, live, busy, generation, followEnd]);

  useEffect(() => {
    measureActiveTurn();
    scheduleMeasure();
  }, [measureActiveTurn, scheduleMeasure, first]);

  useEffect(() => {
    const scroller = scroll.current;
    if (!scroller) return undefined;
    const onWheel = (event) => {
      clearJumpLock();
      if (event.deltaY < 0) {
        follow.current = false;
        setReadingFrom((prev) => prev ?? messageOffset + first);
      }
      scheduleMeasure();
    };
    const onTouchStart = () => {
      clearJumpLock();
    };
    const onScrollEnd = () => {
      clearJumpLock();
      measureActiveTurn();
    };
    scroller.addEventListener("wheel", onWheel, { passive: true });
    scroller.addEventListener("touchstart", onTouchStart, { passive: true });
    scroller.addEventListener("scrollend", onScrollEnd);

    let observer;
    if (typeof ResizeObserver === "function") {
      observer = new ResizeObserver(() => {
        followEnd();
        scheduleMeasure();
      });
      observer.observe(scroller);
      if (columnRef.current) observer.observe(columnRef.current);
    }
    const onVisible = () => {
      if (!document.hidden) {
        followEnd();
        scheduleMeasure();
      }
    };
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("focus", onVisible);
    return () => {
      scroller.removeEventListener("wheel", onWheel);
      scroller.removeEventListener("touchstart", onTouchStart);
      scroller.removeEventListener("scrollend", onScrollEnd);
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("focus", onVisible);
      observer?.disconnect();
    };
  }, [scroll, follow, first, messageOffset, clearJumpLock, measureActiveTurn, scheduleMeasure, followEnd]);

  const performJump = useCallback(
    (jump) => {
      const scroller = scroll.current;
      if (!scroller || !jump) return false;
      const target = scroller.querySelector(
        `[data-message-index="${jump.messageIndex}"]`,
      );
      if (!target) return false;

      const containerRect = scroller.getBoundingClientRect();
      const targetRect = target.getBoundingClientRect();
      const rawTop = scroller.scrollTop + (targetRect.top - containerRect.top) - 24;
      const maxScroll = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
      const nextTop = Math.max(0, Math.min(rawTop, maxScroll));
      const reduced =
        typeof window !== "undefined" &&
        window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches;
      // An explicit history jump is a reading position, including near the end.
      const targetFollow = false;
      const alreadyThere = Math.abs(scroller.scrollTop - nextTop) <= 2;

      follow.current = targetFollow;
      if (!follow.current) setReadingFrom(messageOffset + first);
      lastScrollTopRef.current = nextTop;
      clearJumpLock();
      if (!jump.instant && !reduced && !alreadyThere) {
        jumpLockRef.current = {
          index: jump.turnIndex,
          follow: targetFollow,
          nextTop,
        };
      }
      setActiveTurnIndex(jump.turnIndex);

      if (typeof scroller.scrollTo === "function") {
        scroller.scrollTo({
          top: nextTop,
          behavior: jump.instant || reduced ? "auto" : "smooth",
        });
      } else {
        scroller.scrollTop = nextTop;
      }

      if (highlightTimerRef.current) clearTimeout(highlightTimerRef.current);
      highlightedNodeRef.current?.classList.remove("is-turn-nav-target");
      if (!reduced) {
        target.classList.add("is-turn-nav-target");
        highlightedNodeRef.current = target;
        highlightTimerRef.current = window.setTimeout(() => {
          target.classList.remove("is-turn-nav-target");
          if (highlightedNodeRef.current === target) {
            highlightedNodeRef.current = null;
          }
        }, 1150);
      }

      if (jump.fromKeyboard) {
        if (!target.hasAttribute("tabindex")) target.setAttribute("tabindex", "-1");
        target.focus({ preventScroll: true });
      }
      return true;
    },
    [scroll, follow, first, messageOffset, clearJumpLock, measureActiveTurn],
  );

  const handleJump = useCallback(
    (turn, turnIndex, { fromKeyboard = false } = {}) => {
      const jump = {
        messageIndex: messageOffset + turn.localIndex,
        turnIndex,
        // A pending full transcript can move the loading header during a
        // native smooth scroll, whose destination uses the old coordinates.
        instant: earlier || turn.localIndex < first,
        fromKeyboard,
      };
      if (turn.localIndex < first) {
        follow.current = false;
        clearJumpLock();
        anchor.current = null;
        pendingJumpRef.current = jump;
        const nextStart = Math.max(0, turn.localIndex - 4);
        setReadingFrom(messageOffset + nextStart);
        setLimit(messages.length - nextStart);
        return;
      }
      pendingJumpRef.current = null;
      performJump(jump);
    },
    [first, earlier, messageOffset, messages.length, performJump, follow, clearJumpLock],
  );

  function showEarlier() {
    follow.current = false;
    clearJumpLock();
    const row = scroll.current.querySelector("[data-message-index]");
    if (row) anchor.current = { row, top: row.getBoundingClientRect().top };
    const start = Math.max(0, first - pageSize);
    setReadingFrom(messageOffset + start);
    setLimit(messages.length - start);
  }

  useLayoutEffect(() => {
    const pending = pendingJumpRef.current;
    if (pending && performJump(pending)) {
      pendingJumpRef.current = null;
      anchor.current = null;
      return;
    }
    const saved = anchor.current;
    if (saved?.row.isConnected) {
      scroll.current.scrollTop += saved.row.getBoundingClientRect().top - saved.top;
      lastScrollTopRef.current = scroll.current.scrollTop;
    }
    anchor.current = null;
  }, [first, messages.length, scroll, performJump]);

  function onScroll(event) {
    const el = event.currentTarget;
    if (!el.clientHeight) return;
    const prevTop = lastScrollTopRef.current;
    const prevSize = lastSizeRef.current;
    const layoutChanged = prevSize && (prevSize.height !== el.scrollHeight || prevSize.client !== el.clientHeight);
    lastScrollTopRef.current = el.scrollTop;
    lastSizeRef.current = { height: el.scrollHeight, client: el.clientHeight };
    const lock = jumpLockRef.current;
    const jumping = !!lock;
    if (jumping) {
      follow.current = lock.follow;
      if (Math.abs(el.scrollTop - lock.nextTop) <= 2) {
        clearJumpLock();
      }
      setReadingFrom(lock.follow ? null : messageOffset + first);
      scheduleMeasure();
      return;
    }
    const distFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    const scrollingUp = el.scrollTop < prevTop - 2;
    const atBottom = scrollingUp ? distFromBottom < 12 : distFromBottom < 110;
    // Layout anchoring and fractional scroll clamping also emit scroll events.
    // They must preserve an explicit reading position, including near the end.
    if (!layoutChanged && Math.abs(el.scrollTop - prevTop) > 2) follow.current = atBottom;
    // Keep the passage on screen if another message arrives while reading.
    setReadingFrom(follow.current ? null : messageOffset + first);
    scheduleMeasure();
  }

  return (
    <div className="message-stage">
      <div className="message-scroll" ref={scroll} onScroll={onScroll}>
        <div className="message-column" ref={columnRef}>
          {loading ? <div className="loading-session">正在恢复对话…</div> : null}
          {earlier ? <div className="loading-session">正在补齐更早的消息…</div> : null}
          {first > 0 ? (
            <button type="button" className="message-history-more" onClick={showEarlier}>
              显示更早的消息
            </button>
          ) : null}
          {messages.slice(first).map((message, offset) => renderMessage(message, first + offset))}
          {children}
        </div>
      </div>
      <TurnNavigator
        turns={turns}
        activeIndex={activeTurnIndex}
        onJump={handleJump}
      />
    </div>
  );
}
