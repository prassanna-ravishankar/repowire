import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { arrivals, useSticky } from "./sticky";

/** A scroller whose geometry the test sets: jsdom has no layout. */
function geometry(el: HTMLElement, height: number, client = 100) {
  Object.defineProperty(el, "scrollHeight", { configurable: true, get: () => height });
  Object.defineProperty(el, "clientHeight", { configurable: true, get: () => client });
}

function List({ ids, own = [] }: { ids: string[]; own?: string[] }) {
  const { scroller, atEnd, unseen, jump, keep, onScroll } = useSticky<HTMLDivElement>(ids, (id) => own.includes(id));
  return (
    <div>
      <div ref={scroller} onScroll={onScroll} data-testid="scroller">
        {ids.map((id) => (
          <p key={id} data-item-id={id}>
            {id}
          </p>
        ))}
      </div>
      <span data-testid="state">{`${atEnd ? "end" : "away"}:${unseen}`}</span>
      <button onClick={jump}>jump</button>
      <button onClick={keep}>keep</button>
    </div>
  );
}

describe("useSticky", () => {
  it("follows the newest item at the end, counts arrivals away from it, and jumps back", () => {
    const { rerender } = render(<List ids={["a"]} />);
    const el = screen.getByTestId("scroller");
    geometry(el, 1000);
    // At the end: a new item keeps the reader at the end.
    rerender(<List ids={["a", "b"]} />);
    expect(el.scrollTop).toBe(1000);
    expect(screen.getByTestId("state").textContent).toBe("end:0");

    // The reader scrolls up: the place is kept, and arrivals are counted.
    act(() => {
      el.scrollTop = 200;
      fireEvent.scroll(el);
    });
    expect(screen.getByTestId("state").textContent).toBe("away:0");
    geometry(el, 1400);
    rerender(<List ids={["a", "b", "c", "d"]} />);
    expect(el.scrollTop).toBe(200);
    expect(screen.getByTestId("state").textContent).toBe("away:2");

    // Older items paged in above are not arrivals.
    rerender(<List ids={["z", "a", "b", "c", "d"]} />);
    expect(screen.getByTestId("state").textContent).toBe("away:2");

    // Jump: back at the end, nothing unseen, following again.
    fireEvent.click(screen.getByText("jump"));
    expect(el.scrollTop).toBe(1400);
    expect(screen.getByTestId("state").textContent).toBe("end:0");
    geometry(el, 1600);
    rerender(<List ids={["z", "a", "b", "c", "d", "e"]} />);
    expect(el.scrollTop).toBe(1600);
  });

  it("reaching the end by scrolling rejoins and clears the count", () => {
    const { rerender } = render(<List ids={["a"]} />);
    const el = screen.getByTestId("scroller");
    geometry(el, 1000);
    act(() => {
      el.scrollTop = 900;
      fireEvent.scroll(el);
    });
    act(() => {
      el.scrollTop = 100;
      fireEvent.scroll(el);
    });
    rerender(<List ids={["a", "b"]} />);
    expect(screen.getByTestId("state").textContent).toBe("away:1");
    act(() => {
      el.scrollTop = 880; // within 48px of the end
      fireEvent.scroll(el);
    });
    expect(screen.getByTestId("state").textContent).toBe("end:0");
  });

  it("never counts the reader's own items as new", () => {
    const { rerender } = render(<List ids={["a"]} />);
    const el = screen.getByTestId("scroller");
    geometry(el, 1000);
    act(() => {
      el.scrollTop = 900;
      fireEvent.scroll(el);
    });
    act(() => {
      el.scrollTop = 100;
      fireEvent.scroll(el);
    });
    rerender(<List ids={["a", "mine", "theirs"]} own={["mine"]} />);
    expect(screen.getByTestId("state").textContent).toBe("away:1");
  });

  it("keeps the reader's place when older items load above, even at the end of a short thread", () => {
    const { rerender } = render(<List ids={["c", "d"]} />);
    const el = screen.getByTestId("scroller");
    geometry(el, 100);
    fireEvent.click(screen.getByText("keep"));
    geometry(el, 600);
    el.scrollTop = 0;
    rerender(<List ids={["a", "b", "c", "d"]} />);
    // Not thrown to the bottom: no layout in jsdom, so the row stays at 0.
    expect(el.scrollTop).toBe(0);
    expect(screen.getByTestId("state").textContent).toBe("away:0");
  });
});

describe("arrivals", () => {
  it("counts after the last old id still present", () => {
    expect(arrivals(["a", "b", "c"], ["a", "b", "c", "d"])).toEqual(["d"]);
    // c was removed (closed): b anchors, d arrived.
    expect(arrivals(["a", "b", "c"], ["a", "b", "d"])).toEqual(["d"]);
    // Older paged in above: nothing arrived.
    expect(arrivals(["b", "c"], ["a", "b", "c"])).toEqual([]);
    // Nothing old left: every new id.
    expect(arrivals(["x"], ["a", "b"])).toEqual(["a", "b"]);
  });
});
