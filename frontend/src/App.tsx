import { useEffect, useState } from "react";
import { LogOut } from "lucide-react";
import { ApiError, api, messageOf, type Session } from "./api";
import { Archive } from "./Archive";
import { Card } from "./Card";
import { Brand, Loading, Notice } from "./common";
import { Health } from "./Health";
import { Login } from "./Login";

function currentFile() {
  return /^#\/files\/([a-f0-9]{64})$/.exec(location.hash)?.[1];
}

export function App() {
  const [session, setSession] = useState<Session | null>();
  const [issue, setIssue] = useState("");
  const [sha, setSha] = useState(currentFile);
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
      setIssue("Сеанс завершён. Войдите снова.");
      setSession(null);
    }
    function navigate() {
      setSha(currentFile());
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
  async function logout() {
    try {
      if (session) await api.logout(session.csrf_token);
    } catch (cause) {
      if (!(cause instanceof ApiError && cause.status === 401)) {
        setIssue(messageOf(cause));
        return;
      }
    }
    setSession(null);
    setIssue("");
    location.hash = "/";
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
  return (
    <>
      <header>
        <div className="wrap">
          <Brand />
          <span className="product">Auto File Research</span>
          <Health />
          <button className="plain logout" onClick={logout} aria-label="Выйти">
            <LogOut />
            <span>Выйти</span>
          </button>
        </div>
      </header>
      {issue && (
        <div className="wrap">
          <Notice retry={logout}>{issue}</Notice>
        </div>
      )}
      {sha ? (
        <Card sha={sha} key={sha} csrf={session.csrf_token} />
      ) : (
        <Archive csrf={session.csrf_token} />
      )}
    </>
  );
}
