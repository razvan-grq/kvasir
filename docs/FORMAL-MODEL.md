# Kvasir — Formal Set-Theoretic & Algebraic Model (`docs/FORMAL-MODEL.md`)

> **Design background.** Written before or during the first implementation and not kept in step with the code. The [worker playbook](WORKER-PLAYBOOK.md) and the [protocol](../spec/PROTOCOL-V2.md) describe current behavior. See the [documentation index](README.md).

> A minimal mathematical foundation for N-family async agent coordination. Every symbol maps to an executable primitive or verifiable invariant; extrapolations at the bottom show new system behaviors that fall straight out of the formalism.
>
> **Note on document evolution:** Sections 1–3 below preserve the initial v1→v2 algebraic sketch and are **superseded** where they differ from **Section 4** (patches for product-lattice evidence, integer leaky gate, bounded leases, Dershowitz–Manna termination), **Section 5** (Lean/flow math objects), and the authoritative normative specification in [`spec/PROTOCOL-V2.md`](../spec/PROTOCOL-V2.md).

---

## 1. Fundamental Sets & Lattices

| Symbol | Definition | Concrete Meaning |
|---|---|---|
| $\mathcal{F} = \{f_1, \dots, f_n\}$ | Finite set of independent model families | `gemini`, `claude`, `codex`, `local`, ... |
| $\mathcal{C}$ | Finite set of capability tags | `wide-refactor`, `adversarial-audit`, `spec-design`, `ci`, ... |
| $\mathcal{S}$ | Repository state space (Git commit DAG) | Commits / trees $s \in \mathcal{S}$, patches $\delta \in \Delta\mathcal{S}$ |
| $\mathcal{P}$ | Repository file/module path space | File scopes $\sigma \subseteq \mathcal{P}$; patch footprint $\operatorname{supp}(\delta) \subseteq \mathcal{P}$ |
| $(\mathcal{E}, \le)$ | Evidence total order | $\bot < \text{read} < \text{reproduced} < \text{verified-test} < \text{verified-live}$ |
| $\mathcal{K} = \mathcal{G} \sqcup \mathcal{M} \sqcup \mathcal{R}$ | Durable knowledge space | Executable checks $\mathcal{G}$ (lint/test), playbooks $\mathcal{M}$, specs $\mathcal{R}$ |
| $\mathcal{T} = \{1, 2, 3\}$ | Cost/reasoning tiers inside a family | Fast/watcher (`1`), Builder (`2`), Deep reasoning (`3`) |

### Handoff Tuple ($\mathcal{H}$)
A handoff $h \in \mathcal{H}$ is an immutable-core record with mutable lifecycle metadata:
$$h = \bigl(\text{id},\; \text{stm},\; f_{\text{owner}},\; c,\; \sigma,\; s_{\text{base}},\; r,\; R_{\max},\; e,\; \text{st}\bigr)$$
where:
- $\text{stm}$ is the stimulus thread ID owned by $f_{\text{owner}} \in \mathcal{F}$,
- $c \in \mathcal{C}$ is the requested capability, $\sigma \subseteq \mathcal{P}$ is its file scope,
- $r \in \{0, \dots, R_{\max}\}$ is the current round,
- $e \in \mathbb{N}$ is the monotonic **fencing epoch** (incremented on every claim/reclaim),
- $\text{st} \in \{\text{ready},\; \text{claimed},\; \text{delivered},\; \text{settled},\; \text{escalated},\; \text{dlq}\}$.

---

## 2. Core Operators & Algebraic Laws

### 2.1 Capability Routing & Failover ($\rho$)
Let $W : \mathcal{F} \times \mathcal{C} \to \mathbb{R}$ be the empirical weight matrix (learned from `events.jsonl`, `B-15`) and $A \subseteq \mathcal{F}$ be the set of healthy, under-budget families (bulkheads `C-14`).

$$\rho(c, A) = \begin{cases} \arg\max_{f \in A} W(f, c) & \text{if } A \neq \emptyset \\ \bot \text{ (escalate to owner)} & \text{if } A = \emptyset \end{cases}$$

**Failover is set subtraction:** if $f^* = \rho(c, A)$ times out or rejects, the bus increments epoch $e \leftarrow e + 1$ and re-routes to $\rho(c, A \setminus \{f^*\})$.

### 2.2 Disjoint Worktree Decomposition & Commutative Merge ($\oplus$)
A Stimulus Owner splits a stimulus into slices $\{h_1, \dots, h_k\}$. Two slices are **conflict-free** iff their scopes are disjoint:
$$\sigma(h_i) \cap \sigma(h_j) = \emptyset$$

Each worker executes $\Phi_f(s_{\text{base}}, h_i) = (\delta_i, \varepsilon_i)$ subject to three hard acceptance guards:
1. **Scope containment:** $\operatorname{supp}(\delta_i) \subseteq \sigma(h_i)$
2. **Fencing validity (`C-13`):** $e(\delta_i) = e_{\text{active}}(h_i)$
3. **Evidence floor:** $\varepsilon_i \ge \varepsilon_{\min}(c, \sigma_i)$

When scopes are pairwise disjoint, patch integration $(\Delta\mathcal{S}, \oplus, \mathbf{0})$ forms a **commutative monoid** on that wave:
$$\delta_i \oplus \delta_j = \delta_j \oplus \delta_i, \qquad (\delta_i \oplus \delta_j) \oplus \delta_k = \delta_i \oplus (\delta_j \oplus \delta_k)$$
Only $f_{\text{owner}}$ commits $s_{\text{next}} = s_{\text{base}} \oplus \bigoplus_{i=1}^k \delta_i$ (**Saga atomicity `C-15`**).

### 2.3 Unified Escalation / Firing Gate ($\Theta$)
Let a slice accumulate a multiset of findings $X$, each with base severity $w(x) \in \mathbb{R}_{\ge 0}$ (e.g., $\text{High}=10,\; \text{Med}=4,\; \text{Low}=1$). Let:
- $\alpha : \mathcal{P}(\mathcal{P}) \to [1, \infty]$ be the path risk/sensitization multiplier (`B-02` nociception: $\alpha(\text{AUTH/IO}) = \infty$; `B-03` sensitization: temporarily elevated after a recent incident, decaying exponentially over time $\alpha_t(\sigma) = 1 + (\alpha_0 - 1)e^{-\lambda t}$),
- $\theta(\mu) \in \mathbb{R}_{>0}$ be the firing threshold set by global operating mode $\mu \in \{\text{cruise}, \text{strict}, \text{incident}\}$ (`B-21` neuromodulation).

A cross-family review/escalation fires iff:
$$\Theta(X, \sigma, \mu) \iff \alpha(\sigma) \cdot \sum_{x \in X} w(x) \;\ge\; \theta(\mu)$$

One inequality simultaneously captures:
- **Single High/Med finding** crossing $\theta$,
- **Spatial/temporal summation (`B-20`)** of many Low findings in one scope,
- **Nociception (`B-02`)** where security-critical paths always trigger ($\alpha = \infty$),
- **Operating modes (`B-21`)** shifting sensitivity globally without editing per-rule configs.

### 2.4 Guaranteed Termination (Well-Founded Lyapunov Potential)
Define the termination potential of any active handoff $h$:
$$V(h) = \bigl(R_{\max} - r(h),\;\; |A_{\text{untried}}(h)|\bigr) \in \mathbb{N} \times \mathbb{N}$$
under lexicographic order $<_{\text{lex}}$.
- Every retry/escalation round strictly decreases $R_{\max} - r(h)$.
- Every failover within a round strictly decreases $|A_{\text{untried}}(h)|$.
- When $V(h) = (0, 0)$, the only legal transitions are `settled`, `escalated` (to owner), or `dlq`.

Since $(\mathbb{N} \times \mathbb{N}, <_{\text{lex}})$ has no infinite descending chains, **runaway loops (`A-14`) are mathematically impossible**.

### 2.5 Distillation & Thymic Validity (`B-01`, `B-11`)
On any resolved stall trace $\tau$, Kvasir applies distillation $\mathcal{D}(\tau) \in \mathcal{K}$ with strict preference order:
$$\mathcal{G}\text{ (executable check)} \;\succ\; \mathcal{R}\text{ (spec invariant)} \;\succ\; \mathcal{M}\text{ (declarative playbook)}$$
Every newly distilled check $g \in \mathcal{G}$ (modeled as a boolean predicate $g : \mathcal{S} \to \{0, 1\}$) must satisfy the **Thymic Selection Law**:
$$g(s_{\text{buggy}}) = 0 \quad \land \quad g(s_{\text{fixed}}) = 1$$
Any check that fails this test is rejected before entering the suite (eliminates vacuous or flaky guards).

---

## 3. Extrapolations (New Capabilities Implied by the Math)

1. **Conflict-Graph Wave Scheduler:** Given requested slices $\{h_1, \dots, h_m\}$, build the scope-overlap graph $G = (V, E)$ with $(h_i, h_j) \in E \iff \sigma_i \cap \sigma_j \neq \emptyset$. Graph coloring partitions the work into the **exact minimum number of parallel conflict-free waves** automatically—no manual guesswork.
2. **Orthogonality-Weighted Escalation (`B-12` Degeneracy):** When picking a second-opinion or tiebreaker family for a stalled handoff from $f_{\text{src}}$, maximize **capability × cognitive diversity**, not capability alone:
   $$f_{\text{review}} = \arg\max_{f \in A} \Bigl( W(f, c) \cdot \operatorname{div}(f, f_{\text{src}}) \Bigr), \quad \operatorname{div}(f, f) = 0$$
   where $\operatorname{div}(f_a, f_b) \in [0, 1]$ is estimated from historical uncorrelated-bug catch rates in `events.jsonl`.
3. **Quiescence as a Fixed Point (Trigger for `kvasir dream`):** Let $\Sigma$ be the full bus state and $T$ the single-step transition operator. The system is **quiescent** iff:
   $$T(\Sigma) = \Sigma \;\land\; \{h \in \Sigma : \text{st}(h) \in \{\text{ready}, \text{claimed}\}\} = \emptyset$$
   Offline maintenance (playbook staleness reconsolidation `B-09`, weight updates `B-15`, worktree/archive pruning `B-25`) runs **only at fixed points** so maintenance never races active work.
4. **3-Family Quorum / Majority Gate (`C-03`):** For a binary decision predicate $q(s) \in \{0, 1\}$ (e.g., release sign-off or disputed design choice) across 3 independent families:
   $$\operatorname{quorum}_3(s) = \mathbb{I}\!\left[\sum_{f \in \{f_1, f_2, f_3\}} q_f(s) \ge 2\right]$$
   Escalation to owner occurs iff the vote is incomplete (timeout/abstain) or a family raises a verified counterexample ($\varepsilon \ge \text{reproduced}$), because **one reproduced counterexample overrides any `[read]` majority**!
5. **Playbook Staleness Metric (`B-09` / `B-14`):** For playbook $m \in \mathcal{M}$ tied to file set $\sigma(m)$ at commit $s_m$, define drift:
   $$\operatorname{drift}(m, s_{\text{HEAD}}) = \frac{|\{p \in \sigma(m) : \text{changed}(p, s_m, s_{\text{HEAD}})\}|}{|\sigma(m)|}$$
   Automatically flag $m$ for reconsolidation when $\operatorname{drift}(m) > \delta_{\max}$ or time since `last_recalled` exceeds TTL.

---

## 4. Claude: Review & Additions

- **Author:** `claude` | **Timestamp:** `2026-12-18T22:08+02:00` | **Commit:** *(pre-repo)* | **Status:** `open`
- **Evidence:** `[read]`. These are modeling proposals: no parameter has been fitted to data. Cited results (Bernstein's conditions, separation algebras, Dershowitz–Manna, chromatic number, Rescorla–Wagner, metastable failures) are standard.
- **Scope:** Sections 1–3 are left unchanged. §4.1 reviews them; §4.2–§4.11 add to them. Where a subsection replaces part of Sections 1–3, it says so.
- **Rule for keeping a formula:** it stays only if it is at least one of *checkable* (a model checker or property test can falsify it), *measurable* (its parameters can be fitted from `events.jsonl`), *predictive* (it predicts something we can test), or *generative* (it exposes a missing mechanism, §4.9). Otherwise it is notation and should go.

### 4.1 Review of Sections 1–3

| # | Where | Issue | Proposed fix |
|---|---|---|---|
| R1 | §2.3 gate | A plain sum over all findings never forgets, so Lows accumulate forever and every long-lived scope eventually fires. Nothing stops a scope from firing again immediately. With $\alpha = \infty$ and no findings, $\infty \cdot 0$ is undefined, yet nociception must fire *regardless* of findings. | Leaky integrator with cooldown, and nociception as a separate disjunct (§4.3). |
| R2 | §2.2 merge | $\oplus$ is defined only on patches with disjoint support, so it is a **partial** commutative monoid (a separation algebra), not a monoid. Disjoint *write* scopes do not make slices independent: a signature change in file X breaks a caller in file Y. | Read and write sets with Bernstein's conditions, plus a mandatory integration check (§4.2). |
| R3 | §2.4 termination | `renew` does not decrease $V(h)$, so a family can hold a claim forever. $V$ is per handoff, but handoffs spawn replies; a reply that restarts at $r = 0$ escapes the bound. | A lease cap, and a multiset potential over all active handoffs or rounds counted from the root stimulus (§4.4). |
| R4 | §2.1 routing | $\arg\max W$ never explores: $W$ only learns about families it already picks, so the first leader keeps winning. | Delta-rule update plus Thompson sampling (§4.6). |
| R5 | §1 evidence | The total order mixes two axes: how real the observation was and what keeps it true. `verified-test` and `verified-live` are incomparable. | A product lattice $\Phi \times \Gamma$ (§4.7). |
| R6 | §3.1 waves | The minimum number of conflict-free waves is the chromatic number $\chi(G)$, which is NP-hard in general. | Greedy coloring (e.g. DSATUR) as an upper bound; exact search only for small slice counts. With ordering dependencies between slices, this becomes scheduling with precedence constraints, not plain coloring. |
| R7 | §3.5 drift | A changed-file ratio is fine for playbooks, but too coarse for executable checks: one changed function can invalidate a check. | For checks, use a hash manifest of covered functions plus a sync commit: any change makes the check stale (as in `BuilderIO/agent-native` `verify-execution-lease`). |
| R8 | §3.2 diversity | $W \cdot \operatorname{div}$ is a heuristic with no defined $\operatorname{div}$. | Define it through miss correlation (§4.8); $\operatorname{div} \approx 1 - \rho$. |
| R9 | §2.5 thymic law | A check can pass the buggy/fixed test and still be flaky or fail on current HEAD. | Also require $g(s_{\text{HEAD}}) = 1$, determinism over $k$ repeated runs, and a kept set of mutations that must keep failing. |

### 4.2 Slice Independence (replaces the disjointness condition in §2.2)

Give each slice a read set $R_i \subseteq \mathcal{P}$ and a write set $W_i \subseteq \mathcal{P}$ (so $\sigma_i = W_i$). Two slices are independent iff **Bernstein's conditions** hold:
$$\operatorname{indep}(h_i, h_j) \iff W_i \cap W_j = \emptyset \;\land\; W_i \cap R_j = \emptyset \;\land\; R_i \cap W_j = \emptyset$$

Patch composition $(\Delta\mathcal{S}, \oplus, \mathbf{0})$ is a **partial commutative monoid**: $\delta_i \oplus \delta_j$ is defined only when the supports are disjoint. This is the separation algebra of separation logic (Calcagno, O'Hearn & Yang, 2007).

**Why it matters (the frame property):** if a check $g$ reads only files in $\operatorname{reads}(g)$, and $\operatorname{reads}(g) \cap W_j = \emptyset$, then
$$g(s \oplus \delta_i \oplus \delta_j) = g(s \oplus \delta_i)$$
A slice verified on its own footprint stays verified after a disjoint slice is merged.

**Practical gap:** true read sets (imports, transitive dependencies, generated code) are hard to know. So either over-approximate $R_i$, or keep a mandatory integration check $g_{\text{all}}(s_{\text{next}}) = 1$ before the Stimulus Owner commits. The second option is cheaper and always needed anyway.

Conflict graph for §3.1: $(h_i, h_j) \in E \iff \lnot \operatorname{indep}(h_i, h_j)$.

### 4.3 Gate with Leak, Cooldown and a Separate Pain Channel (replaces §2.3)

Per scope $a$ (a spec ID, a file set, or a domain), in discrete time $t$:
$$v_a(t+1) = \lambda \, v_a(t) + \alpha_a(t) \sum_{x \in X_a(t)} w(x), \qquad 0 \le \lambda < 1$$
$$\operatorname{fire}_a(t) \iff \operatorname{noci}_a(t) \;\lor\; \bigl(v_a(t) \ge \theta(\mu) \;\land\; t - t^{\text{last}}_a \ge \tau_{\text{ref}}\bigr)$$
- $\operatorname{noci}_a(t)$: $a \cap \mathcal{P}_{\text{risk}} \neq \emptyset$ and $a$ changed since its last review. It fires once per change, not continuously (`B-02`).
- On firing: $v_a \leftarrow 0$, $t^{\text{last}}_a \leftarrow t$ (refractory period `B-16`).
- $\alpha_a(t)$ is the finite sensitization gain from §2.3 (`B-03`).
- §2.3 is the special case $\lambda = 1$, $\tau_{\text{ref}} = 0$. The jkscli v1 gate (`A-07`) is $\lambda = 0$: each finding is judged alone.

**Predictions (testable once tuned):**
- A burst of $n$ Lows at once fires iff $n \ge \lceil \theta / (\alpha \, w_L) \rceil$.
- Lows arriving steadily at $r$ per tick approach $v^* = \alpha \, w_L \, r / (1 - \lambda)$, so they eventually fire iff
  $$r > \frac{\theta \, (1 - \lambda)}{\alpha \, w_L}$$
- Re-review rate per scope is at most $1/\tau_{\text{ref}}$.

**Habituation (`B-04`):** for a repeated finding class $\kappa$ already judged benign, $w_\kappa \leftarrow (1 - \eta_h)\, w_\kappa$ per repetition, recovering toward its base value $w_\kappa \leftarrow w_\kappa + \beta (w^0_\kappa - w_\kappa)$ per quiet period.

### 4.4 Termination and Liveness (patches §2.4)

1. **Lease cap:** a claim may be renewed only while $t - t_{\text{claimed}} \le L_{\max}$; after that it is forcibly expired and re-offered. `renew` can no longer hold a claim forever.
2. **Spawned handoffs:** take the potential of the whole bus as the multiset $\Psi = \{\!\{ V(h) : h \text{ active} \}\!\}$. If every step either settles a handoff or replaces it with finitely many handoffs of strictly smaller $V$, then $\Psi$ decreases in the **Dershowitz–Manna multiset ordering**, which is well-founded. The concrete condition: a reply or sub-handoff $h'$ spawned from $h$ must satisfy $V(h') <_{\text{lex}} V(h)$. Inheriting the parent's round counter plus one is enough. This is the formal reason v1 counted rounds from the root impulse.
3. **Termination is not liveness.** Termination rules out infinite runs; it does not promise that a ready handoff is ever claimed. Add, under weak fairness of `claim` and `expire` and at least one available family per capability:
   - **L1 (no stranded handoff):** $\Box\bigl(\text{st}(h) = \text{ready} \Rightarrow \Diamond\, \text{st}(h) \neq \text{ready}\bigr)$
   - **L2 (every stimulus ends):** $\Diamond\bigl(\text{settled}(\text{stm}) \lor \text{escalated}(\text{stm})\bigr)$

### 4.5 Feedback and Flow

**4.5.1 Set-point loop (`A-05` homeostasis).** Sensor $y_t$ (e.g. open High findings), set point $r$, plant $y_{t+1} = y_t - g\,u_t + d_t$ (fixing reduces $y$; $d_t$ is the disturbance from other work), controller $u_t = \operatorname{clamp}\bigl(K (y_t - r),\, 0,\, u_{\max}\bigr)$. While unsaturated, the error $e_t = y_t - r$ evolves as
$$e_{t+1} = (1 - gK)\, e_t + d_t$$
so the loop is stable iff $0 < gK < 2$, overshoots when $gK > 1$, and diverges when $gK \ge 2$. Since $g$ is unknown at first, start with a small $K$. A **dampener** accepts a patch $\delta$ only if $y(s \oplus \delta) \le y(s)$. The budgets (`A-08`) and round cap (`A-06`) are the saturation $u_{\max}$.

**4.5.2 Backpressure (`C-01`).** Findings arrive at rate $\lambda_f$ and are fixed at rate $\mu_f$. The backlog stays bounded iff $\lambda_f < \mu_f$; by Little's law the mean open backlog is $L = \lambda_f W$ (with $W$ the mean time to fix). If findings scale with delivered work, $\lambda_f = k\,u$, then the sustainable work rate is
$$u < \mu_f / k$$
Rule: stop issuing new `delegate` handoffs while $L > L_{\max}$. The backlog inhibits its own source, like end-product inhibition in metabolism.

**4.5.3 Retry amplification and metastability (`A-14`, `C-05`).** With $a_i$ attempts at layer $i$, the worst case is $\prod_i a_i$ calls per request. With per-attempt failure probability $p$ and up to $R$ retries, the expected attempts per request are $(1 - p^{R+1})/(1 - p)$. If $p$ rises with load, $p = f(\lambda_{\text{eff}}/\mu)$, the offered load is a fixed point:
$$\lambda_{\text{eff}} = \lambda \cdot \frac{1 - p^{R+1}}{1 - p}, \qquad p = f\!\left(\frac{\lambda_{\text{eff}}}{\mu}\right)$$
This can have two stable solutions, healthy and overloaded, which is a **metastable failure** (Bronson et al., HotOS 2021): the system stays overloaded after the trigger is gone. The Kvasir instance is re-offers on TTL expiry when families time out *because* they are overloaded. Countermeasures: cap re-offers per handoff, use exponential backoff with jitter, and define an explicit reset (pause re-offers for one TTL and drain) for when the overloaded state is detected.

**4.5.4 Soft round cap (`A-06`).** As an alternative to the cliff at $R_{\max}$, let effort in round $k$ be $u_k = u_0 \gamma^k$ with $0 < \gamma < 1$, so the total is bounded by $u_0/(1 - \gamma)$. This is the short-term-depression reading of `A-06`. It can be combined with the hard cap.

### 4.6 Routing That Learns (patches §2.1)

**Update (delta rule):** after each outcome $o \in [0, 1]$ (slice delivered green, finding confirmed):
$$W(f, c) \leftarrow W(f, c) + \eta\,\bigl(o - W(f, c)\bigr)$$
The term $o - W(f, c)$ is a **prediction error** (Rescorla–Wagner; dopamine reward prediction error, Schultz, Dayan & Montague 1997). *Vocabulary note:* error-driven learning is a closer match for `B-15` than Hebbian co-activation. Proposal: relabel `B-15` or mark it `loose`.

**Choice (exploration):** keep $\operatorname{Beta}(\alpha_{fc}, \beta_{fc})$ per (family, capability); on success $\alpha_{fc} \mathrel{+}= 1$, on failure $\beta_{fc} \mathrel{+}= 1$. Route by Thompson sampling:
$$\rho(c, A) = \arg\max_{f \in A} \tilde{\theta}_f, \qquad \tilde{\theta}_f \sim \operatorname{Beta}(\alpha_{fc}, \beta_{fc})$$
The configured ranked lists become the prior $(\alpha^0, \beta^0)$. Operating modes (`B-21`) set how much to explore: `cruise` explores, while `strict` and `incident` exploit (and `incident` also lowers $\theta$ in §4.3). Failover stays the set subtraction from §2.1.

### 4.7 Evidence as a Product Lattice (patches §1)

- **Fidelity** $\Phi = \{\bot < \text{read} < \text{reproduced} < \text{live}\}$: how real the observation was.
- **Permanence** $\Gamma = \{\text{none} < \text{manual} < \text{automated} < \text{runtime}\}$: what keeps it true.
- Evidence $\varepsilon = (\varphi, \gamma) \in \Phi \times \Gamma$, ordered component-wise.

Consequences:
- `verified-test` $= (\text{reproduced}, \text{automated})$ and `verified-live` $= (\text{live}, \text{none})$ are **incomparable**, which is why the single list felt wrong.
- **Conjunction:** $\varepsilon(A \land B) = \varepsilon(A) \sqcap \varepsilon(B)$ (component-wise minimum): a conclusion is only as strong as its weakest premise.
- **Independent confirmation:** take the join $\sqcup$ (component-wise maximum) over independent supports.
- **Decay (`B-09`):** a change to a claim's covered code sets $\varphi \leftarrow \text{read}$ and leaves $\gamma$; the next automated run restores $\varphi$. Evidence freshness is the time since $\varphi$ was last earned.
- The §2.2 evidence floor becomes $\varepsilon_i \ge \varepsilon_{\min}(c, \sigma_i)$ in this order. Proposed defaults: $(\text{reproduced}, \text{automated})$ generally, and $(\text{live}, \text{automated})$ when $\sigma_i \cap \mathcal{P}_{\text{risk}} \neq \emptyset$.
- The §3.4 override reads: a counterexample with $\varphi \ge \text{reproduced}$ overrides any majority with $\varphi = \text{read}$.
- The same split appears independently in `cameronraysmith/vanixiets` `stigmergic-convention` (separate `confidence` and `regression-guard` fields).

### 4.8 Reviewer Diversity (grounds §3.2)

Let $M_i \in \{0, 1\}$ be "reviewer $i$ misses a given bug", with $p_i = P(M_i = 1)$ and miss correlation $\rho_{ij}$. Then
$$P(M_i = 1 \land M_j = 1) = p_i p_j + \rho_{ij} \sqrt{p_i (1 - p_i)\, p_j (1 - p_j)}$$
- With $p = 0.3$ for both: $\rho = 0$ gives $0.09$; $\rho = 0.8$ gives $0.09 + 0.8 \times 0.21 = 0.258$. **Low correlation is worth more than accuracy.**
- Choose the second reviewer by minimizing that probability against the source family, which replaces the $W \cdot \operatorname{div}$ heuristic:
  $$f_{\text{review}} = \arg\min_{f \in A \setminus \{f_{\text{src}}\}} \Bigl( p_f\, p_{\text{src}} + \rho_{f,\text{src}} \sqrt{p_f (1 - p_f)\, p_{\text{src}} (1 - p_{\text{src}})} \Bigr)$$
- Under independence a third reviewer lowers the joint miss probability by $p_1 p_2 (1 - p_3)$: small, unless its correlation with both is low or the path is in $\mathcal{P}_{\text{risk}}$.
- The §3.4 quorum assumes independent votes; correlated families count as fewer effective votes.
- **Estimation:** $p_f$ needs findings with ground truth (confirmed by a test or fix); $\rho$ needs overlapping reviews of the same changes. Neither exists in the data yet.

### 4.9 Mapping Between Domains (the extrapolation engine)

Let $N$ be biological mechanisms (`VOCABULARY.md` A-/B- entries), $S$ systems mechanisms (C- entries and Kvasir primitives), and $M$ math objects. Define two partial maps:
$$\mu_N : N \rightharpoonup M, \qquad \mu_S : S \rightharpoonup M$$
- A mapping $n \sim s$ is **grounded** iff $\mu_N(n) = \mu_S(s)$.
- The vocabulary's accuracy column becomes a definition, not a judgment: **exact** = same object with the same operators and parameter roles; **loose** = same family of objects but a different operator (e.g. geometric decay vs. hard saturation for `A-06`); **name-only** = no shared object.
- **Generative gaps:** $\mu_N(N) \setminus \mu_S(S)$ are math objects with a biological instance but no systems instance in Kvasir: candidate mechanisms. The reverse set, $\mu_S(S) \setminus \mu_N(N)$, lists systems mechanisms whose math has no biological instance yet: places to search biology.
- **Transfer:** any result proved for $m \in M$ applies to every mechanism mapped to $m$.
- If more rigor is ever needed, structure-preserving maps between such collections are what category theory calls functors. The two partial maps above are enough to start.

| Math object $m$ | Biological instance | Systems / Kvasir instance | Result that transfers | IDs |
|---|---|---|---|---|
| Leaky integrate-and-fire | Membrane potential, summation, refractory period | Gate §4.3 | Rate threshold $r > \theta(1-\lambda)/(\alpha w_L)$ | `A-07`, `B-16`, `B-20` |
| Delta rule / prediction error | Dopamine reward prediction error | Routing weights §4.6 | Convergence of the moving average; bandit regret bounds | `B-15`, `B-23` |
| Negative feedback with gain | Physiological homeostasis | Set-point loop §4.5.1 | Stability iff $0 < gK < 2$ | `A-05` |
| Queue with feedback inhibition | Metabolic end-product inhibition | Backpressure §4.5.2 | Bounded iff $\lambda_f < \mu_f$; Little's law | `C-01` |
| Bistable fixed point | Attractor states (persistent activity) | Metastable re-offer storms §4.5.3 | Hysteresis: removing the trigger does not restore health; a reset is needed | `A-14` |
| Correlated Bernoulli misses | Degeneracy | Cross-family review §4.8 | Joint miss formula | `B-12`, `C-03` |
| Common fixed point of update maps | Stigmergy settling | Quiescence §3.3 | Convergence via a strictly decreasing potential | `B-18`, `A-05` |
| Partial commutative monoid | *(gap: none found yet)* | Worktree slices §4.2 | Frame property (local reasoning) | `C-15` |
| Product lattice | *(gap: none found yet)* | Evidence §4.7 | Meet for conjunction | `B-09` |
| Well-founded multiset order | *(gap)* | Termination §4.4 | Dershowitz–Manna | `A-14` |

**Worked extrapolation (a candidate new vocabulary entry):** the bistable row predicts a Kvasir failure mode not yet in `VOCABULARY.md`. After a rate-limit incident, re-offers can keep families busy timing out each other's handoffs even after the limits lift. The biological analog is the inhibitory input that ends persistent activity; the systems mechanism is an explicit **reset**: pause re-offers for one TTL and drain. Proposed as a new `B-` / `C-` pair.

### 4.10 What to Measure (`events.jsonl` fields)

| Parameter | Used in | Needs logged per event |
|---|---|---|
| $\lambda$, $w$, $\theta$, $\tau_{\text{ref}}$ | §4.3 | Findings with scope, severity, and later confirmation |
| $g$, $d_t$ | §4.5.1 | Sensor value per loop run |
| $\lambda_f$, $\mu_f$, $k$ | §4.5.2 | Finding open/close times; work size per slice |
| $f$ (failure vs. load) | §4.5.3 | Timeouts and re-offers with each family's load at the time |
| $\alpha_{fc}$, $\beta_{fc}$ | §4.6 | Outcome per delivered slice |
| $p_f$, $\rho$ | §4.8 | Overlapping reviews with confirmed-bug labels |
| Tokens and wall time per handoff | budgets, `B-13` | Resource counters |
| $R_i$, $W_i$ declared vs. touched | §4.2, `B-06` | Intent log entries |

The jkscli seed has 51 events: enough to define these fields, not to fit any parameter.

### 4.11 Next Steps

1. **TLA+ model** of the handoff lifecycle (§1 tuple, §2.2 guards, §4.4). Invariants: single holder; a stale epoch never commits (`C-13`); epochs are monotonic; at most one completion per handoff; waves satisfy Bernstein's conditions. Liveness: L1, L2. **Mutations that must fail:** drop the epoch check on completion; drop the epoch increment on claim; remove `expire`; allow unbounded `renew`. Tools: `backnotprop/pstack` `create-formal-verification-skill` and `apache/cassandra` `tla-plus` (see `useful-skills.md` §6).
2. **Property tests** for the pure functions in §4.3 and §4.7.
3. **Simulations** of §4.5.3 and §4.8 with synthetic parameters, before real data exists.
4. **Add a math-object column** ($\mu$) to `VOCABULARY.md`, so §4.9's gaps can be read off directly.

---

## 5. Manufacturing / Flow Addendum (Section L Integration)

- **Author:** `antigravity` | **Timestamp:** `2026-12-19T00:38+02:00` | **Status:** `open` | **Evidence:** `[read]`

Extends §4.9 with a third partial map $\mu_L : L \rightharpoonup M$ from `VOCABULARY.md` Section L (lean / Toyota Production System / product-development flow) into math objects $M$.

### 5.1 New Math Objects Unlocked by $\mu_L$

| Math object $m$ | Lean instance ($L$) | Bio instance ($N$) | Kvasir / Systems instance ($S$) | Result that transfers | IDs |
|---|---|---|---|---|---|
| Batch-size U-curve (EOQ) | Small batches + SMED changeover | *(gap)* | Optimal slice size vs. worktree/cache/context setup cost | Total cost $C(b) = S/b + H \cdot b$ minimized at $b^* = \sqrt{S/H}$; shrinking slices only pays if changeover $S$ is reduced first | `L-05`, `L-06` |
| Serial reliability (product yield) | First-pass yield / Rolled Throughput Yield | *(gap)* | Multi-stage handoff pipeline (`split → build → review → integrate`) | $\text{RTY} = \prod_{i=1}^k \text{FPY}_i$; every added stage compounds rework unless $\text{FPY}_i \approx 1$ | `L-14` |
| Bottleneck / min-cut capacity | Theory of Constraints (Drum-Buffer-Rope) | Rate-limiting enzyme (`B-26`) | Integration / owner-review bottleneck | Pipeline throughput $\Theta = \min_j \mu_j$; adding families outside the bottleneck adds zero throughput and increases WIP/wait | `L-07`, `B-26`, `L-04` |
| Out-of-sample holdout oracle | Independent inspection / holdout acceptance | *(gap; complements `B-12`)* | Verifier-only acceptance scenarios invisible to implementer | Prevents Goodharting the visible test suite even under multi-family review | `L-15` |
| Perishable queue + WSJF scheduling | Branch spoilage + Cost of Delay | *(gap)* | Worktree age decay + priority under WIP cap | Unmerged branches accumulate conflict risk super-linearly with age; dispatch $\arg\max(\text{CoD}_i / d_i)$ under WIP limit | `L-18`, `L-04` |

### 5.2 Coupling Back to §4.5 and §4.6

- **SPC tampering bound on §4.6 (`L-13`):** adjusting routing weights $W(f,c)$ or gate thresholds on every single outlier is Deming's funnel tampering (inflates output variance, analogous to $gK \ge 2$ in §4.5.1). Require small learning rate $\eta$ and only trigger policy/mode changes when rolling metrics cross control limits.
- **Andon authority (`L-02`):** any active family $f \in F$ (not only the Stimulus Owner) may emit a `halt` / `incident` transition for a stimulus; the event log records the caller and evidence tag so `kvasir status` surfaces who pulled the cord and why.

### 5.3 Additional `events.jsonl` Fields (extends §4.10)

| Field | Used in | Purpose |
|---|---|---|
| `setup_ms` | `L-06` (EOQ $S$) | Worktree creation + cache warm-up + kit load duration per slice |
| `slice_files`, `slice_loc` | `L-05` (EOQ $b$) | Measure batch size vs. gate pass rate and merge conflict rate |
| `first_pass` (bool) | `L-14` (FPY/RTY) | Whether a slice cleared its gate on round 1 without rework |
| `branch_age_s` | `L-18` | Time from worktree creation to merge/abort (tracks spoilage) |
| `holdout_passed` (bool) | `L-15` | Result of verifier-only acceptance scenarios, separated from self-tests |
