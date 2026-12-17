"use strict";

const sizingForm = document.getElementById("journal-calculator");
if (sizingForm && typeof fetch === "function") {
  const output = document.getElementById("journal-calculator-output");
  const error = document.getElementById("journal-calculator-error");
  const warning = document.getElementById("journal-calculator-warning");
  const submit = sizingForm.querySelector('button[type="submit"]');

  sizingForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    submit.disabled = true;
    output.hidden = true;
    error.textContent = "";
    try {
      const response = await fetch(sizingForm.action, {
        method: "POST",
        headers: {Accept: "application/json"},
        body: new URLSearchParams(new FormData(sizingForm)),
      });
      const page = await response.json();
      if (!response.ok) {
        error.textContent = page.Error;
        return;
      }
      const result = page.Result;
      for (const field of output.querySelectorAll("[data-sizing]")) {
        const key = field.dataset.sizing;
        if (key === "TargetR") {
          field.textContent = result.TargetR?.map((r) => r + "R").join(" · ") || "—";
        } else if (key === "Blended") {
          field.textContent = result.Blended ? result.Blended + "R" : "—";
        } else {
          field.textContent = result[key];
        }
      }
      warning.hidden = !result.Warn;
      output.hidden = false;
    } catch {
      error.textContent = "계산 결과를 불러오지 못했습니다. 다시 시도하세요.";
    } finally {
      submit.disabled = false;
    }
  });
}
