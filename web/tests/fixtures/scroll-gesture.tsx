import React, { useState } from "react";
import { createRoot } from "react-dom/client";
import { ScrollToBottomButton } from "../../src/components/common/ScrollToBottomButton";
function App() {
  const [result, setResult] = useState("");
  return <><ScrollToBottomButton label="latest" jumpToTurnLabel="turn" onClick={() => setResult("latest")} onJumpToTurn={() => setResult("turn")} /><output>{result}</output></>;
}
createRoot(document.getElementById("root")!).render(<App />);
