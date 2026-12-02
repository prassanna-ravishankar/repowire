import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { HomeOfflineBanner } from "./HomeOfflineBanner";

describe("HomeOfflineBanner", () => {
  it("is the sentence alone, other machines online or not (the Machines page lists them)", () => {
    render(<HomeOfflineBanner offline={{ homeId: "laptop", online: ["desk", "box", "pi"] }} />);
    expect(screen.getByTestId("home-offline").textContent).toBe(
      "Your home machine, laptop, is offline. Your inbox and messages wait there until it is back.",
    );
  });

  it("with nothing else online, the sentence stands alone", () => {
    render(<HomeOfflineBanner offline={{ homeId: "", online: [] }} />);
    expect(screen.getByTestId("home-offline").textContent).toBe("Your home machine is offline. Your inbox and messages wait there until it is back.");
  });
});
