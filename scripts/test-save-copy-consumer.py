#!/usr/bin/env python3
"""Exercise the actual Foundation/Observation consumer with the real protected lease.
No UIKit, network, app sandbox or user files are exercised by this runner.
"""
import json
import pathlib
import subprocess
import tempfile

repo = pathlib.Path(__file__).resolve().parents[1]
with tempfile.TemporaryDirectory(prefix="repowire-save-copy-consumer-") as directory:
    package = pathlib.Path(directory)
    source = package / "Sources" / "SaveCopyConsumer"
    tests = package / "Tests" / "SaveCopyConsumerTests"
    source.mkdir(parents=True)
    tests.mkdir(parents=True)
    (source / "SaveCopyController.swift").symlink_to(
        repo / "ios" / "Repowire" / "Features" / "SaveCopyController.swift"
    )
    (tests / "SaveCopyControllerTests.swift").symlink_to(
        repo / "ios" / "RepowireConsumerTests" / "SaveCopyControllerTests.swift"
    )
    kit = json.dumps(str(repo / "ios" / "RepowireKit"))
    (package / "Package.swift").write_text(
        "// swift-tools-version: 6.0\nimport PackageDescription\n"
        "let package = Package(name: \"SaveCopyConsumer\", platforms: [.macOS(.v15)],"
        f"dependencies: [.package(path: {kit})],"
        "targets: [.target(name: \"SaveCopyConsumer\", dependencies: "
        "[.product(name: \"RepowireKit\", package: \"RepowireKit\")]),"
        ".testTarget(name: \"SaveCopyConsumerTests\", dependencies: "
        "[\"SaveCopyConsumer\", .product(name: \"RepowireKit\", package: \"RepowireKit\")])])\n"
    )
    result = subprocess.run(
        [
            "swift", "test", "--package-path", str(package),
            "--cache-path", str(package / "cache"),
            "--config-path", str(package / "config"),
            "--security-path", str(package / "security"),
        ],
        check=False,
    )
    raise SystemExit(result.returncode)
