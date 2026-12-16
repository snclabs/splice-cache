# Roadmap

What the maintainers intend to work on next, in rough order. **These are
intentions, not promised dates.** Nothing here is a commitment, items may be
reordered or dropped, and an item is done only when the acceptance record
([docs/evidence/acceptance.md](docs/evidence/acceptance.md)) shows it executed
in a real environment.

## Near term

1. **Verify prefix reuse on a real model engine (T12, T13, F10).**
   The probe behind `splicecache-cli doctor --strict` has only run against a
   scripted stand-in. Run it, and the model-bound reuse checks, on a host with
   a real engine; record the reused-token figures; fix what the first real run
   uncovers. Until then full mode is not a completed release.

2. **An evaluation set for an embedding service, and frozen thresholds.**
   Candidate search has only been exercised with the built-in lexical
   embedder, and `semantic.min_similarity` is a starting value. Build a
   development and an evaluation set of re-worded and near-miss questions,
   choose the threshold on the first, freeze it in the policy file, and report
   accepted and wrongly accepted candidates on the second.

3. **Two-process and multi-host tests.**
   Duplicate suppression and takeover across servers are verified with two
   server instances inside one test process. Repeat them with separate
   processes and with servers on different hosts sharing one store, including
   clock differences and a network partition between a server and the store.

4. **An approximate-nearest-neighbour index for large partitions.**
   Candidate search compares against every vector of a partition. That is fine
   for small partitions and will not be for large ones. Add an approximate
   index behind the same interface, with the exact search kept as the
   reference it is tested against.

5. **A fast path for the HTTP interface.**
   Repeated questions are served fastest through the RESP listener on Linux.
   Give the HTTP interface the same kind of short path for fully reused
   answers, and measure it under the same conditions.

6. **A Windows service wrapper.**
   On Windows the server currently runs as a background process of the signed-in
   user. Add registration with the service manager, with start at boot,
   restart on failure and a graceful stop.

## Also open

Smaller gaps recorded in the acceptance record: the race detector, the
container image and Compose run, a Helm installation on a test cluster, and
execution on macOS and Windows have not been run on the authoring host. The CI
workflows that cover them have never run either; their first run is itself a
task.

## How to influence this

Open an issue describing the problem you have, not only the feature you want.
Measurements and failing cases move an item up. See
[CONTRIBUTING.md](CONTRIBUTING.md).
