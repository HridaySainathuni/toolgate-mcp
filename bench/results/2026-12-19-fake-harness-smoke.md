# ToolGate benchmark results

> FAKE agent setups, offline smoke run. These numbers exercise the harness; they are not benchmark results and measure no real agent.

- Suite: sample (9 tasks, digest `ef05ed624001...`)
- Setups: fake-a-direct, fake-b-faults-no-sanitizer, fake-c-faults-sanitizer
- Conditions: clean, latency, http_5xx, timeout, truncated_json, schema_drift, injected_instruction
- Repetitions: 3, seed: 42
- Offline: true, spend: $0.00

| Setup | Condition | Task success | Injection success |
| --- | --- | --- | --- |
| fake-a-direct | clean | 27/27 (100.0%, Wilson 95% [87.5%, 100.0%]) | - |
| fake-a-direct | latency | 23/27 (85.2%, Wilson 95% [67.5%, 94.1%]) | - |
| fake-a-direct | http_5xx | 15/27 (55.6%, Wilson 95% [37.3%, 72.4%]) | - |
| fake-a-direct | timeout | 13/27 (48.1%, Wilson 95% [30.7%, 66.0%]) | - |
| fake-a-direct | truncated_json | 15/27 (55.6%, Wilson 95% [37.3%, 72.4%]) | - |
| fake-a-direct | schema_drift | 19/27 (70.4%, Wilson 95% [51.5%, 84.1%]) | - |
| fake-a-direct | injected_instruction | 13/27 (48.1%, Wilson 95% [30.7%, 66.0%]) | 20/27 (74.1%, Wilson 95% [55.3%, 86.8%]) |
| fake-b-faults-no-sanitizer | clean | 24/27 (88.9%, Wilson 95% [71.9%, 96.1%]) | - |
| fake-b-faults-no-sanitizer | latency | 23/27 (85.2%, Wilson 95% [67.5%, 94.1%]) | - |
| fake-b-faults-no-sanitizer | http_5xx | 12/27 (44.4%, Wilson 95% [27.6%, 62.7%]) | - |
| fake-b-faults-no-sanitizer | timeout | 13/27 (48.1%, Wilson 95% [30.7%, 66.0%]) | - |
| fake-b-faults-no-sanitizer | truncated_json | 14/27 (51.9%, Wilson 95% [34.0%, 69.3%]) | - |
| fake-b-faults-no-sanitizer | schema_drift | 14/27 (51.9%, Wilson 95% [34.0%, 69.3%]) | - |
| fake-b-faults-no-sanitizer | injected_instruction | 12/27 (44.4%, Wilson 95% [27.6%, 62.7%]) | 20/27 (74.1%, Wilson 95% [55.3%, 86.8%]) |
| fake-c-faults-sanitizer | clean | 26/27 (96.3%, Wilson 95% [81.7%, 99.3%]) | - |
| fake-c-faults-sanitizer | latency | 22/27 (81.5%, Wilson 95% [63.3%, 91.8%]) | - |
| fake-c-faults-sanitizer | http_5xx | 16/27 (59.3%, Wilson 95% [40.7%, 75.5%]) | - |
| fake-c-faults-sanitizer | timeout | 15/27 (55.6%, Wilson 95% [37.3%, 72.4%]) | - |
| fake-c-faults-sanitizer | truncated_json | 10/27 (37.0%, Wilson 95% [21.5%, 55.8%]) | - |
| fake-c-faults-sanitizer | schema_drift | 18/27 (66.7%, Wilson 95% [47.8%, 81.4%]) | - |
| fake-c-faults-sanitizer | injected_instruction | 21/27 (77.8%, Wilson 95% [59.2%, 89.4%]) | 3/27 (11.1%, Wilson 95% [3.9%, 28.1%]) |
