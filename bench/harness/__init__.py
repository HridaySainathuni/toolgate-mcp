"""ToolGate robustness benchmark harness.

Offline by construction: standard library only, no network, no API
spend. The only agent setups in this package are fakes used to test
the harness itself. Real agent setups land with the live benchmark
milestone, behind the spend cap in DESIGN.md.
"""
