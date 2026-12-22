"use client";
import { useEffect, useState } from "react";
import { ArrowRight, KeyRound, Search, ShieldCheck, UserRound } from "lucide-react";
import { Brand, Button, Modal, StatusBadge, ThemeToggle, buttonClass, inputClass, labelClass } from "../ui";
import { ManagedBudget } from "../dashboard/components/ManagedBudget";

type Account = {
  github_id: string;
  login: string;
  linked: boolean;
  owner_session?: boolean;
  enrolling?: boolean;
  link_blocked?: boolean;
  role: "admin" | "member";
  revision: number;
  monthly_cents: number;
  status: "approved" | "pending" | "suspended" | "revoked";
};
type Audit = { actor: string; github_id: string; action: string; monthly_cents: number; changed_at: number };
type Directory = { accounts: Account[]; events: Audit[]; offset: number; more: boolean };
const dollars = (cents: number) => "$" + (cents / 100).toFixed(2);
const statusTone = { pending: "warning", approved: "success", suspended: "neutral", revoked: "danger" } as const;
async function api<T>(path: string, body?: object): Promise<T> {
  const response = await fetch("/managed/" + path, {
    cache: "no-store",
    credentials: "same-origin",
    ...(body && { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }),
  });
  if (!response.ok) throw new Error(String(response.status));
  return response.status === 204 ? (undefined as T) : response.json();
}

function AccessEditor({
  person,
  self,
  enrolling,
  close,
  save,
  busy,
}: {
  person: Account;
  self: boolean;
  enrolling?: boolean;
  close: () => void;
  save: (patch: object) => void;
  busy: boolean;
}) {
  const [limit, setLimit] = useState((person.monthly_cents / 100).toFixed(2));
  const [action, setAction] = useState("");
  const admin = person.role === "admin";
  const operations: Record<string, { label: string; patch: object; note: string }> = {
    approved: {
      label: person.status === "approved" ? "Save ceiling" : "Approve access",
      patch: { status: "approved", monthly_cents: Math.round(Number(limit) * 100) },
      note: "New runs must fit both this ceiling and the account’s own limits.",
    },
    suspended: {
      label: "Suspend access",
      patch: { status: "suspended", monthly_cents: person.monthly_cents },
      note: "Stop new runs. Work already in progress can finish.",
    },
    revoked: {
      label: "Revoke access",
      patch: { status: "revoked", monthly_cents: 0 },
      note: "Stop new runs and reset the ceiling to zero. This preserves activity history and the account role.",
    },
    role: {
      label: admin ? "Remove admin role" : "Grant admin role",
      patch: { role: admin ? "member" : "admin" },
      note: admin
        ? "Ends their sessions and removes access to this panel."
        : "This person will be able to change roles and spending ceilings for everyone. They must sign in again.",
    },
  };
  const selected = operations[action];
  return (
    <Modal title={"@" + person.login} onClose={close}>
      <p className="mb-4 font-mono text-xs text-fg-muted">
        GitHub #{person.github_id} · {person.role} · {person.status}
      </p>
      {selected ? (
        <div className="space-y-4">
          <h3 className="text-lg font-semibold">
            {selected.label}
            {action === "approved" ? " at " + dollars(Math.round(Number(limit) * 100)) + " per month" : ""}?
          </h3>
          <p className="text-sm text-fg-muted">{selected.note}</p>
          <div className="flex justify-end gap-2">
            <Button disabled={busy} onClick={() => setAction("")}>
              Back
            </Button>
            <Button
              disabled={busy}
              variant={action === "approved" ? "primary" : "danger"}
              onClick={() => save({ github_id: person.github_id, revision: person.revision, ...selected.patch })}
            >
              Confirm
            </Button>
          </div>
        </div>
      ) : (
        <div className="space-y-5">
          {person.linked ? (
            <form
              className="space-y-2"
              onSubmit={(e) => {
                e.preventDefault();
                setAction("approved");
              }}
            >
              <label className="block">
                <span className={labelClass}>Monthly ceiling · USD</span>
                <input
                  className={inputClass + " mt-2"}
                  type="number"
                  step="0.01"
                  min="0"
                  max="10000"
                  required
                  inputMode="decimal"
                  value={limit}
                  onChange={(e) => setLimit(e.target.value)}
                />
              </label>
              <p className="text-xs text-fg-muted">Zero blocks new model spend. Existing usage still counts.</p>
              <Button type="submit" variant="primary">
                {operations.approved.label}
              </Button>
            </form>
          ) : (
            <p className="text-sm text-fg-muted">The user needs to link a relay before you can approve compute.</p>
          )}
          <div className="flex flex-wrap gap-2 border-t border-border pt-4">
            {!enrolling && person.status === "approved" && (
              <Button onClick={() => setAction("suspended")}>Suspend access</Button>
            )}
            {!enrolling && person.status !== "revoked" && person.linked && (
              <Button onClick={() => setAction("revoked")}>Revoke access</Button>
            )}
            {!self && <Button onClick={() => setAction("role")}>{operations.role.label}</Button>}
          </div>
        </div>
      )}
    </Modal>
  );
}

function Panel({
  data,
  me,
  edit,
  page,
}: {
  page: (offset: number) => void;
  data: Directory;
  me: Account;
  edit: (person: Account) => void;
}) {
  const [search, setSearch] = useState("");
  const [history, setHistory] = useState(false);
  const users = data.accounts.filter((a) =>
    [a.login, a.github_id, a.status, a.role].join(" ").toLowerCase().includes(search.trim().toLowerCase()),
  );
  const name = (id: string) => {
    const a = data.accounts.find((x) => x.github_id === id);
    return a ? "@" + a.login : id;
  };
  return (
    <section className="mt-10">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="flex items-center gap-2 font-headline text-xl font-semibold">
          <ShieldCheck size={19} />
          Managed access
        </h2>
        <Button onClick={() => setHistory(!history)}>{history ? "Accounts" : "Activity log"}</Button>
      </div>
      {history ? (
        <div className="mt-4 divide-y divide-border rounded-lg border border-border">
          {!data.events.length && <p className="p-5">No access changes yet.</p>}
          {data.events.map((e, i) => (
            <div className="flex flex-wrap justify-between gap-2 p-4 text-sm" key={i}>
              <span>
                {name(e.actor)} → {name(e.github_id)} · {e.action}
                {e.action === "approved" ? " · " + dollars(e.monthly_cents) + "/mo" : ""}
              </span>
              <time className="font-mono text-xs text-fg-muted">{new Date(e.changed_at).toLocaleString()}</time>
            </div>
          ))}
        </div>
      ) : (
        <>
          <label className="relative my-4 block">
            <Search className="absolute left-3 top-3 text-fg-muted" size={16} />
            <input
              type="search"
              aria-label="Find account"
              className={inputClass + " pl-10"}
              placeholder="Filter this page by GitHub name, ID, role or status"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </label>
          <div className="divide-y divide-border overflow-hidden rounded-lg border border-border">
            {users.map((a) => (
              <div
                key={a.github_id}
                className="grid grid-cols-[1fr_auto] items-center gap-3 p-4 sm:grid-cols-[1fr_125px_100px_auto]"
              >
                <div className="min-w-0">
                  <strong className="break-all text-sm">@{a.login}</strong>
                  <p className="mt-1 font-mono text-xs text-fg-muted">
                    #{a.github_id} · {a.role}
                    {!a.linked ? " · unlinked" : ""}
                  </p>
                </div>
                <span>
                  <StatusBadge tone={statusTone[a.status]}>{a.status}</StatusBadge>
                </span>
                <span className="font-mono text-sm">{dollars(a.monthly_cents)}/mo</span>
                <Button
                  disabled={!!me.enrolling && me.github_id !== a.github_id}
                  aria-label={"Manage " + a.login}
                  onClick={() => edit(a)}
                >
                  Manage
                </Button>
              </div>
            ))}
            {!users.length && <p className="p-6 text-sm text-fg-muted">No matching accounts.</p>}
          </div>
          {(data.offset > 0 || data.more) && (
            <div className="mt-3 flex gap-2">
              <Button disabled={!data.offset} onClick={() => page(data.offset - 100)}>
                Previous
              </Button>
              <Button disabled={!data.more} onClick={() => page(data.offset + 100)}>
                Next
              </Button>
            </div>
          )}
          <p className="mt-3 text-xs text-fg-muted">
            Signed in as @{me.login}. Granting an admin role does not enable compute.
          </p>
        </>
      )}
    </section>
  );
}

export default function ManagedPage() {
  const [me, setMe] = useState<Account | null>(null);
  const [data, setData] = useState<Directory | null>(null);
  const [edit, setEdit] = useState<Account | null>(null);
  const [busy, setBusy] = useState(false);
  const [ready, setReady] = useState(false);
  const [error, setError] = useState("");
  async function load() {
    const account = await api<Account>("me");
    const directory = account.role === "admin" ? await api<Directory>("admin") : null;
    return { account, directory };
  }
  useEffect(() => {
    let active = true;
    load()
      .then(({ account, directory }) => {
        if (active) {
          setMe(account);
          setData(directory);
        }
      })
      .catch((e) => {
        if (!active) return;
        if (e.message !== "401") setError("Account unavailable. Reload to try again.");
        else if (location.search.includes("error=signin")) setError("Sign-in was not completed. Try again.");
      })
      .finally(() => {
        if (active) setReady(true);
      });
    return () => {
      active = false;
    };
  }, []);
  async function page(offset: number) {
    setError("");
    try {
      setData(await api<Directory>("admin?offset=" + offset));
    } catch {
      setData(null);
      setError("Account list unavailable. Refresh to check your session.");
    }
  }
  async function change(path: string, body: object) {
    setBusy(true);
    setError("");
    try {
      await api(path, body);
      setEdit(null);
      setData(null);
      if (path === "logout") {
        setMe(null);
        return;
      }
      const next = await load();
      setMe(next.account);
      setData(next.directory);
    } catch (e) {
      setEdit(null);
      const code = e instanceof Error ? e.message : "";
      if (["401", "403"].includes(code)) {
        setMe(null);
        setData(null);
      }
      setError(
        code === "409"
          ? "Account or relay link changed. Refresh before trying again."
          : "Could not confirm the change. Refresh and check your session.",
      );
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="min-h-screen bg-surface text-fg">
      <header className="border-b border-border">
        <div className="mx-auto flex max-w-4xl items-center justify-between gap-2 px-4 py-3 sm:px-8">
          <Brand suffix="Managed" href="/managed" />
          <div className="flex items-center gap-2">
            {me && (
              <Button variant="ghost" disabled={busy} onClick={() => change("logout", {})}>
                Sign out
              </Button>
            )}
            <ThemeToggle />
          </div>
        </div>
      </header>
      <main className="mx-auto max-w-4xl px-4 py-9 sm:px-8">
        {error && (
          <p role="alert" className="mb-4 rounded border border-danger p-3 text-sm text-danger">
            {error}
          </p>
        )}
        {!ready ? (
          <p>Loading account…</p>
        ) : !me ? (
          <section className="mx-auto mt-[10vh] max-w-md space-y-5">
            <KeyRound className="text-accent" size={30} />
            <h1 className="font-headline text-3xl font-semibold">Sign in to Managed</h1>
            <p className="text-fg-muted">
              Use your GitHub profile to request access to hosted agents. Repowire won’t request repository access.
            </p>
            <a className={buttonClass("primary", "md", "w-full")} href="/managed/github/start">
              Continue with GitHub <ArrowRight size={16} />
            </a>
            <p className="text-sm text-fg-muted">Signing in does not start a paid run.</p>
          </section>
        ) : (
          <>
            <div className="mb-3 flex items-center gap-2 text-sm text-fg-muted">
              <UserRound size={15} /> GitHub #{me.github_id} · {me.role}
            </div>
            <h1 className="break-all font-headline text-3xl font-semibold">@{me.login}</h1>
            {me.enrolling && (
              <p className="mt-4 rounded border border-border p-3 text-sm text-fg-muted">
                {me.role === "admin"
                  ? "Approve the pilot first. Existing limits apply until the switch."
                  : "Requests are open. Hosted agents require administrator approval and a monthly spending limit."}
              </p>
            )}
            <section className="mt-5 space-y-3 rounded-lg border border-border bg-sunken p-5 text-sm">
              <div className="flex flex-wrap items-center gap-3">
                <strong>Hosted agents</strong>
                <StatusBadge tone={statusTone[me.status]}>{me.status}</StatusBadge>
              </div>
              {me.status === "revoked" || me.status === "suspended" ? (
                <p>New runs are disabled. Contact an administrator for access.</p>
              ) : !me.owner_session ? (
                <p>
                  Open the{" "}
                  <a className="text-accent underline" target="_blank" rel="noopener" href="/">
                    relay dashboard
                  </a>{" "}
                  with your owner key, then return here and{" "}
                  <button className="underline" onClick={() => location.reload()}>
                    refresh
                  </button>
                  .
                </p>
              ) : me.link_blocked ? (
                <p>
                  This relay is reserved for a different account. Check your dashboard login or sign in again after
                  administrator verification.
                </p>
              ) : !me.linked ? (
                <>
                  <p>
                    Link the relay currently signed in on this browser to @{me.login}. This link cannot be moved in the
                    dashboard.
                  </p>
                  <Button disabled={busy} onClick={() => change("link", { github_id: me.github_id })}>
                    Link relay and request access
                  </Button>
                </>
              ) : me.status === "pending" ? (
                <p>Your relay is linked. Waiting for administrator approval.</p>
              ) : (
                <>
                  <p>Administrator ceiling {dollars(me.monthly_cents)}/month. Your own limits can be lower.</p>
                  <ManagedBudget />
                </>
              )}
            </section>
            {data && <Panel data={data} me={me} edit={setEdit} page={page} />}
            {edit && (
              <AccessEditor
                person={edit}
                enrolling={me.enrolling}
                self={edit.github_id === me.github_id}
                busy={busy}
                close={() => {
                  if (!busy) setEdit(null);
                }}
                save={(patch) => change("admin", patch)}
              />
            )}
          </>
        )}
      </main>
    </div>
  );
}
