// The question list's two-line prompts (hk 10303). This file loads in the head,
// so the cut is there from the first paint; without it every prompt is whole
// and its button stays hidden.
(() => {
  document.documentElement.classList.add('quiz-list-clip');
  document.addEventListener('DOMContentLoaded', () => {
    for (const button of document.querySelectorAll('.quiz-list-more')) {
      const prompt = document.getElementById(button.getAttribute('aria-controls'));
      const verb = button.querySelector('.quiz-list-more-verb');
      const show = (open) => {
        prompt.classList.toggle('open', open);
        button.setAttribute('aria-expanded', String(open));
        verb.textContent = open ? '접기' : '모두 보기';
      };
      // The button belongs only to a prompt the cut really shortens, so the
      // cut is measured, again whenever the prompt's box changes size.
      const measure = () => {
        const open = prompt.classList.contains('open');
        prompt.classList.remove('open');
        const long = prompt.scrollHeight > prompt.clientHeight + 1;
        button.hidden = !long;
        show(open && long);
      };
      button.addEventListener('click', () => show(!prompt.classList.contains('open')));
      // Measured a frame later: writing inside the observer's own callback can
      // raise the browser's "ResizeObserver loop" error.
      new ResizeObserver(() => requestAnimationFrame(measure)).observe(prompt);
    }
  });
})();
