import { createBrowserRouter } from "react-router-dom";

import { App } from "./App";
import { AddPage } from "./pages/AddPage";
import { BrowsePage } from "./pages/BrowsePage";
import { DownloadsPage } from "./pages/DownloadsPage";
import { HomePage } from "./pages/HomePage";
import { ImportPage } from "./pages/ImportPage";
import { NotFoundPage } from "./pages/NotFoundPage";
import { PlayerPage } from "./pages/PlayerPage";
import { SettingsPage } from "./pages/SettingsPage";
import { TitlePage } from "./pages/TitlePage";

export const router = createBrowserRouter([
  {
    element: <App />,
    children: [
      { index: true, element: <HomePage /> },
      { path: "title/:id", element: <TitlePage /> },
      { path: "play/:episodeId", element: <PlayerPage /> },
      { path: "downloads", element: <DownloadsPage /> },
      { path: "browse", element: <BrowsePage /> },
      { path: "import", element: <ImportPage /> },
      { path: "add", element: <AddPage /> },
      { path: "settings", element: <SettingsPage /> },
      { path: "*", element: <NotFoundPage /> },
    ],
  },
]);
