import { lazy, Suspense, useEffect, useState } from "react";
import "./library.css";
import { LogOut, UserRound, UsersRound } from "lucide-react";
import { ApiError, api, messageOf, type Session } from "./api";

import { Archive } from "./Archive";
import { Card } from "./Card";
import { Brand, Loading, Notice } from "./common";
import { Health } from "./Health";
import { Login } from "./Login";
import { Profile, Users } from "./Accounts";

import GraphEditor, { graphDestination } from "./GraphEditor";
import { searchRoute } from "./searchModel";

const Search = lazy(() => import("./Search"));
const Library = lazy(() => import("./Library"));
export function App() {
  const [session, setSession] = useState<Session | null>();
  const [issue, setIssue] = useState("");
  const [leaving, setLeaving] = useState(false);
  const [route, setRoute] = useState(location.hash);
  const [lastSearch, setLastSearch] = useState("");
  const search = searchRoute(route);
  const library = /^#\/(modules|rules|environments)$/.exec(route)?.[1];
  const sha = /^#\/files\/([a-f0-9]{64})$/.exec(route.split("?")[0] ?? "")?.[1];
  const query = new URLSearchParams(route.split("?")[1]);
  const graph = graphDestination(route);
  const fromSearch =
    (sha || graph) && query.get("from") === "search" ? lastSearch : "";
  const displayedSearch = search ?? searchRoute(fromSearch);
  useEffect(() => {
    const controller = new AbortController();
    api
      .session(controller.signal)
      .then((result) => {
        if (!controller.signal.aborted) setSession(result);
      })
      .catch((cause) => {
        if (controller.signal.aborted) return;
        if (!(cause instanceof ApiError && cause.status === 401))
          setIssue(messageOf(cause));
        setSession(null);
      });
    function expired() {
      setLastSearch("");
      setIssue("Сеанс завершён. Войдите снова.");
      setSession(null);
    }
    function navigate(e: HashChangeEvent) {
      if (!window.dispatchEvent(new Event("afr:leave", { cancelable: true }))) {
        history.replaceState(null, "", e.oldURL);
        return;
      }
      const previous = new URL(e.oldURL).hash;
      if (searchRoute(previous)) setLastSearch(previous);
      setRoute(location.hash);
      window.scrollTo(0, 0);
    }
    // Never open a dropped sample in the browser, including on the login and card pages.
    function preventNavigation(event: DragEvent) {
      if (event.dataTransfer?.types.includes("Files")) event.preventDefault();
    }
    window.addEventListener("dragover", preventNavigation);
    window.addEventListener("drop", preventNavigation);
    window.addEventListener("afr:expired", expired);
    window.addEventListener("hashchange", navigate);
    return () => {
      controller.abort();
      window.removeEventListener("dragover", preventNavigation);
      window.removeEventListener("drop", preventNavigation);
      window.removeEventListener("afr:expired", expired);
      window.removeEventListener("hashchange", navigate);
    };
  }, []);
  useEffect(() => {
    if (!session) return;
    const controller = new AbortController();
    let active = false;
    async function checkSession() {
      if (active || document.hidden) return;
      active = true;
      try {
        const fresh = await api.session(controller.signal);
        if (controller.signal.aborted) return;
        if (
          fresh.csrf_token !== session!.csrf_token ||
          fresh.user.id !== session!.user.id
        ) {
          // A login in another tab must not make an old screen act for a new user.
          location.reload();
        } else if (fresh.user.role !== session!.user.role) setSession(fresh);
      } catch (cause) {
        if (
          !controller.signal.aborted &&
          cause instanceof ApiError &&
          cause.status === 401
        )
          window.dispatchEvent(new Event("afr:expired"));
      } finally {
        active = false;
      }
    }
    const timer = window.setInterval(checkSession, 30000);
    window.addEventListener("afr:refresh-session", checkSession);
    window.addEventListener("focus", checkSession);
    document.addEventListener("visibilitychange", checkSession);
    return () => {
      controller.abort();
      window.clearInterval(timer);
      window.removeEventListener("afr:refresh-session", checkSession);
      window.removeEventListener("focus", checkSession);
      document.removeEventListener("visibilitychange", checkSession);
    };
  }, [session]);
  function clearSession() {
    setSession(null);
    setLastSearch("");
    setIssue("");
    location.hash = "/";
  }
  async function logout() {
    if (leaving) return;
    if (!window.dispatchEvent(new Event("afr:leave", { cancelable: true })))
      return;
    setLeaving(true);
    try {
      if (session) await api.logout(session.csrf_token);
    } catch (cause) {
      if (!(cause instanceof ApiError && cause.status === 401)) {
        setIssue(messageOf(cause));
        return;
      }
    } finally {
      setLeaving(false);
    }
    clearSession();
  }
  if (session === undefined) return <Loading />;
  if (!session)
    return (
      <Login
        initialError={issue}
        onLogin={(user) => {
          setSession(user);
          setIssue("");
        }}
      />
    );
  const intakeToken =
    session.user.role === "viewer" ? undefined : session.csrf_token;
  const admin = session.user.role === "admin";
  return (
    <>
      <header>
        <div className="wrap">
          <Brand />
          <span className="product">Auto File Research</span>
          <Health />
          {admin && (
            <a
              className="account-link"
              href="#/users"
              aria-label="Пользователи"
              title="Пользователи"
              aria-current={route === "#/users" ? "page" : undefined}
            >
              <UsersRound />
              <span>Пользователи</span>
            </a>
          )}
          <a
            className="account-link"
            href="#/profile"
            aria-label={"Профиль " + session.user.login}
            title={"Профиль " + session.user.login}
            aria-current={route === "#/profile" ? "page" : undefined}
          >
            <UserRound />
            <span>{session.user.login}</span>
          </a>
          <button
            className="plain logout"
            onClick={logout}
            disabled={leaving}
            aria-label="Выйти"
          >
            <LogOut />
            <span>Выйти</span>
          </button>
        </div>
      </header>
      <nav className="library-nav" aria-label="Разделы">
        <div className="wrap">
          {Object.entries({
            "/": "Конвейер",
            "/archive": "Архив",
            "/search": "Поиск",
            "/modules": "Модули",
            "/rules": "Правила",
            "/environments": "Окружения",
          }).map(([url, label]) => (
            <a
              key={url}
              href={"#" + url}
              aria-current={
                (search
                  ? "/search"
                  : library
                    ? "/" + library
                    : graph
                      ? "/"
                      : "/archive") === url &&
                !["#/users", "#/profile"].includes(route)
                  ? "page"
                  : undefined
              }
            >
              {label}
            </a>
          ))}
        </div>
      </nav>
      {issue && (
        <div className="wrap">
          <Notice retry={logout}>{issue}</Notice>
        </div>
      )}
      {displayedSearch && (
        <Suspense fallback={<Loading />}>
          <Search
            session={session}
            key={session.user.id + session.user.role}
            route={displayedSearch}
            hidden={!search}
          />
        </Suspense>
      )}
      {search ? null : library ? (
        <Suspense fallback={<Loading />}>
          <Library
            key={library + session.user.role}
            section={library}
            session={session}
          />
        </Suspense>
      ) : route === "#/profile" ? (
        <Profile session={session} onPasswordChanged={clearSession} />
      ) : route === "#/users" ? (
        admin ? (
          <Users session={session} />
        ) : (
          <main className="wrap">
            <Notice>Управление пользователями доступно администратору.</Notice>
            <a href="#/archive">К архиву</a>
          </main>
        )
      ) : sha ? (
        <Card
          sha={sha}
          key={route}
          csrf={session.csrf_token}
          canAnalyze={!!intakeToken}
          runId={query.get("run")?.match(/^[a-f0-9-]{36}$/)?.[0]}
          activationId={query.get("step")?.match(/^[a-f0-9-]{36}$/)?.[0]}
          backTo={fromSearch}
          batchId={query.get("batch") ?? undefined}
          position={query.get("position") ?? undefined}
        />
      ) : graph ? (
        <GraphEditor
          key={route + session.user.id + session.user.role}
          destination={graph}
          session={session}
        />
      ) : (
        <Archive csrf={intakeToken} />
      )}
    </>
  );
}
