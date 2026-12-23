"use strict";

const sizingForm = document.getElementById("journal-calculator");
if (sizingForm && typeof fetch === "function") {
  const output = document.getElementById("journal-calculator-output");
  const error = document.getElementById("journal-calculator-error");
  const warning = document.getElementById("journal-calculator-warning");
  const riskWarning = document.getElementById("journal-risk-warning");
  const streak = document.getElementById("journal-streak");
  const half = document.getElementById("journal-sizing-half");
  const normal = document.getElementById("journal-sizing-normal");
  const pause = document.getElementById("journal-pause");
  const submit = sizingForm.querySelector('button[type="submit"]');

  function showPause(labels) {
    if (!pause) return;
    pause.replaceChildren(...(labels || []).map((label) => {
      const line = document.createElement("p");
      line.className = "empty";
      line.setAttribute("role", "alert");
      line.textContent = "잠시 멈춤: " + label + " 2회 연속";
      return line;
    }));
  }

  function showAmounts(section, amounts) {
    for (const field of section.querySelectorAll("dl [data-sizing]")) {
      field.textContent = amounts[field.dataset.sizing];
    }
    for (const row of section.querySelectorAll("[data-level]")) {
      const level = amounts.Levels[row.dataset.level];
      row.hidden = !level.Quantity;
      for (const field of row.querySelectorAll("[data-sizing]")) {
        field.textContent = level[field.dataset.sizing];
      }
    }
  }

  let pending;
  let calculated = !output.hidden;

  async function calculate() {
    calculated = true;
    pending?.abort();
    const request = new AbortController();
    pending = request;
    submit.disabled = true;
    output.hidden = true;
    error.textContent = "";
    try {
      const response = await fetch(sizingForm.action, {
        method: "POST",
        signal: request.signal,
        headers: {Accept: "application/json"},
        body: new URLSearchParams(new FormData(sizingForm)),
      });
      const page = await response.json();
      if (pending !== request) return;
      if (!page.StreakError) showPause(page.Pause);
      streak.textContent = page.Streak >= 2
        ? "연패 " + page.Streak + "회: 기본 비중의 절반 권장"
        : page.StreakError;
      if (!response.ok) {
        error.textContent = page.Error;
        return;
      }
      const result = page.Result;
      for (const field of output.querySelectorAll(":scope > dl [data-sizing]")) {
        const key = field.dataset.sizing;
        if (key === "TargetR") {
          field.textContent = result.TargetR?.map((r) => r + "R").join(" · ") || "—";
        } else if (key === "Blended") {
          field.textContent = result.Blended ? result.Blended + "R" : "—";
        } else {
          field.textContent = result[key];
        }
      }
      showAmounts(normal, result);
      half.hidden = !result.Half;
      if (result.Half) showAmounts(half, result.Half);
      riskWarning.textContent = result.RiskWarning;
      warning.hidden = !result.Warn;
      output.hidden = false;
    } catch {
      if (pending !== request) return;
      error.textContent = "계산 결과를 불러오지 못했습니다. 다시 시도하세요.";
    } finally {
      if (pending === request) submit.disabled = false;
    }
  }

  sizingForm.addEventListener("submit", (event) => {
    event.preventDefault();
    calculate();
  });
  sizingForm.addEventListener("change", (event) => {
    if (calculated && event.target.matches('input[type="checkbox"]')) calculate();
  });
}
