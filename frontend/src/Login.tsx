import { useState, type FormEvent } from "react";
import { ArrowRight, Eye, EyeOff, KeyRound, LoaderCircle } from "lucide-react";
import { ApiError, api, messageOf, type Session } from "./api";
import { Brand, Notice } from "./common";

export function Login({
  onLogin,
  initialError,
}: {
  onLogin: (session: Session) => void;
  initialError: string;
}) {
  const [password, setPassword] = useState("");
  const [show, setShow] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(initialError);
  async function submit(event: FormEvent) {
    event.preventDefault();
    if (busy || !password) return;
    setBusy(true);
    setError("");
    try {
      onLogin(await api.login(password));
    } catch (cause) {
      setError(
        cause instanceof ApiError && cause.status === 401
          ? "Неверный пароль. Проверьте раскладку и попробуйте ещё раз."
          : messageOf(cause),
      );
      setBusy(false);
    }
  }
  return (
    <main className="login">
      <section className="login-panel">
        <div className="login-art" aria-hidden="true">
          <svg viewBox="0 0 360 360" fill="none">
            <defs>
              <linearGradient id="top" x1="0" x2="0.7" y1="0" y2="1">
                <stop stopColor="white" />
                <stop offset="1" stopColor="#d1dcff" />
              </linearGradient>
              <linearGradient id="base">
                <stop stopColor="#99b8ff" />
                <stop offset="1" stopColor="#5affdc" />
              </linearGradient>
            </defs>
            <g strokeLinejoin="round" strokeWidth="2">
              <path
                d="M37 226 184 144 322 224 176 310Z"
                stroke="#90b2ff"
                strokeDasharray="5 7"
              />
              <path
                d="M59 205 183 133 304 203 179 276Z"
                stroke="#93e9ff"
                fill="url(#base)"
              />
              <path
                d="M59 172 183 100 304 170 179 243Z"
                stroke="#c3d6ff"
                fill="#809dff"
                fillOpacity=".87"
              />
              <path
                d="M59 139 183 67 304 137 179 210Z"
                stroke="white"
                fill="url(#top)"
              />
              <path
                d="M132 137 176 111M157 144 206 115M179 151 222 126M201 158 235 137"
                stroke="#455ff6"
                strokeWidth="9"
                strokeLinecap="round"
              />
            </g>
          </svg>
        </div>
        <form onSubmit={submit}>
          <Brand />
          <h1>Вход в архив</h1>
          <p>
            Загружайте файлы, сверяйте хеши и отслеживайте результаты анализа.
          </p>
          <label htmlFor="password">Пароль оператора</label>
          <div className="password">
            <KeyRound />
            <input
              id="password"
              type={show ? "text" : "password"}
              autoComplete="current-password"
              required
              value={password}
              autoFocus
              onChange={(e) => setPassword(e.target.value)}
            />
            <button
              type="button"
              className="icon"
              aria-label={show ? "Скрыть пароль" : "Показать пароль"}
              onClick={() => setShow(!show)}
            >
              {show ? <EyeOff /> : <Eye />}
            </button>
          </div>
          {error && <Notice>{error}</Notice>}
          <button className="primary" disabled={!password || busy}>
            {busy ? (
              <>
                <LoaderCircle className="spin" />
                Входим…
              </>
            ) : (
              <>
                Войти
                <ArrowRight />
              </>
            )}
          </button>
        </form>
      </section>
    </main>
  );
}
