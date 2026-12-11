import { Download, FolderOpen, Home, Plus, Upload } from "lucide-react";
import { Link, NavLink, Outlet } from "react-router-dom";
import type { ReactNode } from "react";

import { ToastProvider } from "./components/Toast";

interface NavItem {
  to: string;
  label: string;
  icon: ReactNode;
  end?: boolean;
}

const NAV_ITEMS: NavItem[] = [
  {
    to: "/",
    label: "Home",
    icon: <Home aria-hidden="true" className="size-4" />,
    end: true,
  },
  {
    to: "/browse",
    label: "Browse",
    icon: <FolderOpen aria-hidden="true" className="size-4" />,
  },
  {
    to: "/import",
    label: "Import",
    icon: <Upload aria-hidden="true" className="size-4" />,
  },
  {
    to: "/downloads",
    label: "Downloads",
    icon: <Download aria-hidden="true" className="size-4" />,
  },
  {
    to: "/add",
    label: "Add",
    icon: <Plus aria-hidden="true" className="size-4" />,
  },
];

export function App() {
  return (
    <ToastProvider>
    <div className="min-h-screen bg-bg text-text">
      <header className="border-b border-border bg-surface">
        <div className="mx-auto flex max-w-6xl items-center justify-between px-4 py-3">
          <Link
            to="/"
            className="text-base font-semibold tracking-tight text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            Circle<span className="text-accent">Flix</span>
          </Link>
          <nav aria-label="Primary">
            <ul className="flex items-center gap-1">
              {NAV_ITEMS.map((item) => (
                <li key={item.to}>
                  <NavLink
                    to={item.to}
                    end={item.end}
                    aria-label={item.label}
                    title={item.label}
                    className={({ isActive }) =>
                      `group inline-flex items-center gap-0 rounded-md px-2.5 py-2 text-sm font-medium transition duration-200 ease-out focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent sm:gap-2 sm:px-3 ${
                        isActive
                          ? "text-accent"
                          : "text-muted hover:text-text"
                      }`
                    }
                  >
                    {({ isActive }) => (
                      <>
                        {item.icon}
                        <span
                          className={`relative hidden after:absolute after:-bottom-1 after:left-0 after:h-px after:w-full after:origin-left after:bg-accent after:transition-transform after:duration-200 after:ease-out motion-reduce:after:transition-none sm:inline ${
                            isActive
                              ? "after:scale-x-100"
                              : "after:scale-x-0 group-hover:after:scale-x-100"
                          }`}
                        >
                          {item.label}
                        </span>
                      </>
                    )}
                  </NavLink>
                </li>
              ))}
            </ul>
          </nav>
        </div>
      </header>
      <main className="mx-auto max-w-6xl px-4 py-6">
        <Outlet />
      </main>
    </div>
    </ToastProvider>
  );
}
