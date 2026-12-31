export const toTop = () => scrollTo({ top: 0, left: 0, behavior: 'instant' });

export const follow = ({ href }) => {
  const link = document.createElement('a');
  link.href = href;
  document.body.append(link);
  link.click();
  link.remove();
};
