import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, test, vi } from "vitest";
import { createCompany, disableCompany, listCompanies } from "../../api/auth.js";
import { CompaniesScreen } from "./CompaniesScreen.jsx";

vi.mock("../../api/auth.js", () => ({
  createCompany: vi.fn(), listCompanies: vi.fn(), updateCompany: vi.fn(), disableCompany: vi.fn(),
}));

beforeEach(() => vi.resetAllMocks());

test("a failed company list shows a retry before reporting an empty result", async () => {
  const request = Promise.withResolvers();
  listCompanies.mockReturnValueOnce(request.promise).mockResolvedValueOnce({ companies: [] });
  render(<CompaniesScreen />);
  expect(screen.getByRole("status")).toHaveTextContent("Загружаем компании");
  await act(() => request.reject(new Error("network unavailable")));
  expect(screen.getByRole("alert")).toBeVisible();
  expect(screen.queryByText("Пока нет компаний.")).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: "Повторить загрузку" }));
  expect(await screen.findByText("Пока нет компаний.")).toBeVisible();
});

test("create blocks repeated submits, preserves the draft on failure, and shows the saved record on retry", async () => {
  const submit = Promise.withResolvers();
  listCompanies.mockResolvedValue({ companies: [] });
  createCompany.mockReturnValueOnce(submit.promise).mockResolvedValueOnce({ id: "demo", name: "Учебная", login_slug: "demo" });
  render(<CompaniesScreen />);
  await screen.findByText("Пока нет компаний.");
  const name = screen.getByLabelText("Название");
  const slug = screen.getByLabelText("Адрес входа, латиницей");
  await userEvent.type(name, "Учебная");
  await userEvent.type(slug, "demo");
  const button = screen.getByRole("button", { name: "Создать" });
  await userEvent.click(button);
  expect(button).toBeDisabled();
  expect(screen.getByRole("status")).toHaveTextContent("Создаём компанию");
  fireEvent.submit(button.form);
  expect(createCompany).toHaveBeenCalledTimes(1);
  await act(() => submit.reject(new Error("network unavailable")));
  expect(screen.getByRole("alert")).toBeVisible();
  expect(name).toHaveValue("Учебная");
  expect(slug).toHaveValue("demo");
  await userEvent.click(button);
  expect(await screen.findByRole("button", { name: "Учебная" })).toBeVisible();
  expect(name).toHaveValue("");
  expect(slug).toHaveValue("");
});

test("a failed refresh after archiving keeps the previous list and offers a retry", async () => {
  const company = { id: "c1", name: "Учебная", login_slug: "demo" };
  listCompanies.mockResolvedValueOnce({ companies: [company] })
    .mockRejectedValueOnce(new Error("network unavailable"))
    .mockResolvedValueOnce({ companies: [{ ...company, disabled_at: "2026-01-01" }] });
  disableCompany.mockResolvedValueOnce(undefined);
  render(<CompaniesScreen />);
  await userEvent.click(await screen.findByRole("button", { name: "Выключить" }));
  const dialog = screen.getByRole("dialog");
  await userEvent.click(within(dialog).getByRole("button", { name: "Выключить" }));
  expect(disableCompany).toHaveBeenCalledWith(company.id);
  expect(await screen.findByRole("alert")).toBeVisible();
  expect(screen.getByRole("button", { name: "Учебная" })).toBeVisible();
  expect(screen.getByRole("button", { name: "Выключить" })).toBeDisabled();
  await userEvent.click(screen.getByRole("button", { name: "Повторить загрузку" }));
  expect(await screen.findByText("выключена")).toBeVisible();
});
