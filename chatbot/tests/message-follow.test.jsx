import React, {createRef} from "react";
import {act, fireEvent, render, screen, waitFor} from "@testing-library/react";
import {expect, test, vi} from "vitest";
import MessageHistory from "../src/MessageHistory.jsx";

const messages = (n, start = 0) => Array.from({length:n}, (_, i) => ({role:(i+start)%2?"assistant":"user",content:`row-${i+start}`}));
const row = (offset = 0) => (message, index) => <article key={offset+index} data-message-index={offset+index}>{message.content}</article>;

test("initial/background content, iframe reveal and image growth follow only while the reader remains at the end", () => {
  const Previous = globalThis.ResizeObserver;
  const observers = new Set();
  globalThis.ResizeObserver = class {
    constructor(callback) { this.callback=callback; observers.add(this); }
    observe() {}
    disconnect() { observers.delete(this); }
  };
  const resize = () => act(() => {for(const o of observers)o.callback([]);});
  const scroll=createRef(),follow={current:true};
  const view=render(<MessageHistory messages={[]} scroll={scroll} follow={follow} loading renderMessage={row()} />);
  try {
    const el=scroll.current;
    let height=1800,client=0;
    Object.defineProperty(el,"scrollHeight",{get:()=>height});
    Object.defineProperty(el,"clientHeight",{get:()=>client});
    view.rerender(<MessageHistory messages={messages(40)} scroll={scroll} follow={follow} renderMessage={row()} />);
    expect(el.scrollTop).toBe(0);
    client=600;resize();expect(el.scrollTop).toBe(1800);
    height=2100;resize();expect(el.scrollTop).toBe(2100);
    fireEvent.wheel(el,{deltaY:-600});
    el.scrollTop=900;fireEvent.scroll(el);
    expect(follow.current).toBe(false);
    height=2600;resize();
    fireEvent.focus(window);
    expect(el.scrollTop).toBe(900);
    client=0;resize();fireEvent.scroll(el);
    client=600;resize();expect(el.scrollTop).toBe(900);
    // Returning to the actual end enables following again.
    el.scrollTop=2000;fireEvent.scroll(el);expect(follow.current).toBe(true);
    height=2800;resize();expect(el.scrollTop).toBe(2800);
  } finally {view.unmount();globalThis.ResizeObserver=Previous;}
});

test.each([false,true])("a recent transcript keeps the same absolute message when earlier history arrives (outline: %s)", async outline => {
  const scroll=createRef(),follow={current:true};
  const view=render(<MessageHistory messages={messages(40,80)} messageOffset={80} earlier scroll={scroll} follow={follow} renderMessage={row(80)} />);
  const el=scroll.current;
  Object.defineProperty(el,"scrollHeight",{configurable:true,value:6000});
  Object.defineProperty(el,"clientHeight",{configurable:true,value:600});
  el.scrollTop=5000;
  if(outline){
    el.scrollTo=vi.fn(({top})=>{el.scrollTop=top;});
    fireEvent.click(screen.getByRole("button",{name:"对话目录"}),{detail:0});
    fireEvent.click(await screen.findByRole("button",{name:"row-80"}),{detail:1});
    // Settle before the in-flight transcript changes header geometry.
    expect(el.scrollTo).toHaveBeenCalledWith(expect.objectContaining({behavior:"auto"}));
  }else{
    fireEvent.wheel(el,{deltaY:-500});fireEvent.scroll(el);
  }
  const original=el.querySelector('[data-message-index="80"]');
  expect(original).toHaveTextContent("row-80");
  expect(follow.current).toBe(false);
  view.rerender(<MessageHistory messages={messages(120)} messageOffset={0} scroll={scroll} follow={follow} renderMessage={row()} />);
  await waitFor(()=>expect(el.querySelector('[data-message-index="80"]')).toBe(original));
  expect(original).toHaveTextContent("row-80");
  expect(el.querySelector('[data-message-index="0"]')).toBeNull();
  expect(follow.current).toBe(false);
  fireEvent.click(screen.getByText("显示更早的消息"));
  expect(el.querySelector('[data-message-index="40"]')).not.toBeNull();
  expect(follow.current).toBe(false);
});

test("a directory jump near the end remains a reading position when content arrives", async () => {
  const scroll=createRef(),follow={current:true};
  const view=render(<MessageHistory messages={messages(4)} earlier scroll={scroll} follow={follow} renderMessage={row()} />);
  const el=scroll.current;
  let height=1000;
  Object.defineProperty(el,"scrollHeight",{get:()=>height});
  Object.defineProperty(el,"clientHeight",{value:600});
  el.scrollTop=0;
  el.querySelector('[data-message-index="2"]').getBoundingClientRect=()=>({top:900});
  el.scrollTo=({top})=>{el.scrollTop=top;};
  fireEvent.click(screen.getByRole("button",{name:"对话目录"}),{detail:0});
  fireEvent.click(await screen.findByRole("button",{name:"row-2"}),{detail:1});
  expect(el.scrollTop).toBe(400);
  // Real browsers can clamp the integer destination to a fractional maximum.
  el.scrollTop=399.5;
  fireEvent.scroll(el);
  expect(follow.current).toBe(false);
  // Removing the loading header can anchor the viewport at the new bottom.
  height=978;el.scrollTop=377.5;fireEvent.scroll(el);
  expect(follow.current).toBe(false);
  view.rerender(<MessageHistory messages={messages(6)} scroll={scroll} follow={follow} renderMessage={row()} />);
  expect(el.scrollTop).toBe(377.5);
});
