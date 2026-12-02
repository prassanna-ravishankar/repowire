import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { HomeOfflineBanner } from "./HomeOfflineBanner";

describe("HomeOfflineBanner", () => {
  it("names home and the machines still online", () => {
    render(<HomeOfflineBanner offline={{ homeId: "laptop", online: ["desk", "box", "pi"] }} />);
    expect(screen.getByTestId("home-offline").textContent).toBe(
      "Your home computer, laptop, is offline. Your inbox and messages wait there until it is back. Online: desk, box and pi.",
    );
  });

  it("says when nothing else is online", () => {
    render(<HomeOfflineBanner offline={{ homeId: "", online: [] }} />);
    expect(screen.getByTestId("home-offline").textContent).toContain("Your home computer is offline.");
    expect(screen.getByTestId("home-offline").textContent).toContain("No other machine is online.");
  });
});
