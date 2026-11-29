Throwaway spike for ADR-0004 (decoder per item -> raw pipes -> long-lived NVENC encoder). Results: docs/RUNNER.md.

Runs on the target host: `gen.sh` makes test clips, `run.sh TAG OUT [--skip-after S]` runs `feeder.py` with CPU/GPU sampling, `analyze.py OUT` checks timestamp gaps and A/V offsets.
