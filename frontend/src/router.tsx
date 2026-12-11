import { createBrowserRouter } from "react-router-dom";

import { App } from "./App";
import { AddPage } from "./pages/AddPage";
import { DownloadsPage } from "./pages/DownloadsPage";
import { HomePage } from "./pages/HomePage";
import { TitlePage } from "./pages/TitlePage";

export const router = createBrowserRouter([
  {
    element: <App />,
    children: [
      { index: true, element: <HomePage /> },
      { path: "title/:id", element: <TitlePage /> },
      { path: "downloads", element: <DownloadsPage /> },
      { path: "add", element: <AddPage /> },
    ],
  },
]);
