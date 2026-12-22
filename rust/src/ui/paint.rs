//! Draws the window with the processor.
//!
//! NetCombine's window is a few flat shapes and some text. A graphics card would add about
//! 150 MB of driver memory, and keep a laptop's fast graphics chip awake, for no visible gain.
use egui::epaint::textures::TexturesDelta;
use egui::epaint::{ClippedPrimitive, ClippedShape, ImageData, Primitive, Vertex};
use egui::{Color32, Context, Rect, TextureId};
use std::collections::HashMap;
use std::ops::Range;

struct Level {
    w: usize,
    h: usize,
    texels: Vec<Color32>,
}

/// An image, followed by copies of half the size each if it is drawn much smaller.
struct Texture(Vec<Level>);

#[derive(Default)]
pub struct Painter {
    pub width: usize,
    pub height: usize,
    /// `0x00RRGGBB`, row by row from the top.
    pub pixels: Vec<u32>,
    textures: HashMap<TextureId, Texture>,
    /// What `pixels` shows. Empty if everything has to be drawn again.
    shown: Vec<ClippedShape>,
}

/// Columns and rows that may be drawn, end not included.
#[derive(Clone, Copy)]
struct Clip {
    x0: i32,
    y0: i32,
    x1: i32,
    y1: i32,
}

#[derive(Clone, Copy)]
struct Point {
    x: f32,
    y: f32,
    /// Red, green, blue, alpha (0 to 255), then the place in the texture.
    v: [f32; 6],
}

impl Painter {
    pub fn resize(&mut self, width: usize, height: usize) {
        if (self.width, self.height) != (width, height) {
            (self.width, self.height) = (width, height);
            self.pixels = vec![0; width * height];
            self.shown.clear();
        }
    }

    /// Takes over new images. Call before [`paint`](Self::paint).
    pub fn update_textures(&mut self, delta: &TexturesDelta) {
        for (id, parts) in &delta.set {
            for part in parts {
                let ImageData::Color(image) = &part.image;
                let [w, h] = image.resolution();
                if let Some([x, y]) = part.pos {
                    let Some(t) = self.textures.get_mut(id) else { continue };
                    let base = &mut t.0[0];
                    for (row, texels) in image.pixels().chunks_exact(w.max(1)).enumerate() {
                        let at = (y + row) * base.w + x;
                        base.texels[at..at + w].copy_from_slice(texels);
                    }
                } else {
                    // Places in the old image may mean something else in the new one.
                    self.shown.clear();
                    let mut levels = vec![Level { w, h, texels: image.pixels().to_vec() }];
                    while part.options.mipmap_mode.is_some() && levels.last().is_some_and(|l| l.w > 1 && l.h > 1) {
                        levels.push(half(&levels[levels.len() - 1]));
                    }
                    self.textures.insert(*id, Texture(levels));
                }
            }
        }
    }

    /// Forgets images. Call after [`paint`](Self::paint).
    pub fn free_textures(&mut self, delta: &TexturesDelta) {
        for id in &delta.free {
            self.textures.remove(id);
        }
    }

    /// Has the next picture drawn in full.
    #[cfg(test)]
    pub fn forget(&mut self) {
        self.shown.clear();
    }

    /// Draws `shapes`, only where they differ from the last ones. Returns the rows that changed.
    pub fn draw(&mut self, ctx: &Context, shapes: Vec<ClippedShape>, scale: f32, background: Color32) -> Range<usize> {
        let area = self.changed(&shapes, scale);
        if area.x0 >= area.x1 || area.y0 >= area.y1 {
            self.shown = shapes;
            return 0..0;
        }
        let near = |s: &&ClippedShape| {
            let c = self.pixels_of(place(s), scale);
            c.x0 < area.x1 && c.x1 > area.x0 && c.y0 < area.y1 && c.y1 > area.y0
        };
        let jobs = ctx.tessellate(shapes.iter().filter(near).cloned().collect(), scale);
        self.paint(&jobs, scale, background, area);
        self.shown = shapes;
        area.y0 as usize..area.y1 as usize
    }

    /// The smallest area that holds every difference.
    fn changed(&self, shapes: &[ClippedShape], scale: f32) -> Clip {
        if self.shown.len() != shapes.len() {
            return Clip { x0: 0, y0: 0, x1: self.width as i32, y1: self.height as i32 };
        }
        let different = self.shown.iter().zip(shapes).filter(|(old, new)| old != new);
        self.pixels_of(different.fold(Rect::NOTHING, |r, (old, new)| r | place(old) | place(new)), scale)
    }

    /// The pixels a shape may touch, with room for its soft edge.
    fn pixels_of(&self, r: Rect, scale: f32) -> Clip {
        if !r.is_positive() {
            return Clip { x0: 0, y0: 0, x1: 0, y1: 0 };
        }
        let edge = |v: f32, limit: usize| (v as i32).clamp(0, limit as i32);
        Clip {
            x0: edge((r.min.x * scale).floor() - 2.0, self.width),
            y0: edge((r.min.y * scale).floor() - 2.0, self.height),
            x1: edge((r.max.x * scale).ceil() + 2.0, self.width),
            y1: edge((r.max.y * scale).ceil() + 2.0, self.height),
        }
    }

    fn paint(&mut self, jobs: &[ClippedPrimitive], pixels_per_point: f32, background: Color32, area: Clip) {
        for y in area.y0 as usize..area.y1 as usize {
            self.pixels[y * self.width..][area.x0 as usize..area.x1 as usize].fill(pack(background));
        }
        for job in jobs {
            let Primitive::Mesh(mesh) = &job.primitive else { continue };
            let Some(texture) = self.textures.get(&mesh.texture_id) else { continue };
            let edge = |v: f32, from: i32, to: i32| ((v * pixels_per_point).round() as i32).clamp(from, to);
            let clip = Clip {
                x0: edge(job.clip_rect.min.x, area.x0, area.x1),
                y0: edge(job.clip_rect.min.y, area.y0, area.y1),
                x1: edge(job.clip_rect.max.x, area.x0, area.x1),
                y1: edge(job.clip_rect.max.y, area.y0, area.y1),
            };
            let mut canvas = Target { pixels: &mut self.pixels, width: self.width, clip, texture };
            for t in mesh.indices.as_chunks::<3>().0 {
                canvas.triangle([0, 1, 2].map(|i| mesh.vertices[t[i] as usize]), pixels_per_point);
            }
        }
    }
}

/// Where a shape can be seen.
fn place(s: &ClippedShape) -> Rect {
    s.shape.visual_bounding_rect().intersect(s.clip_rect)
}

fn pack(c: Color32) -> u32 {
    u32::from(c.r()) << 16 | u32::from(c.g()) << 8 | u32::from(c.b())
}

/// Puts a colour, already multiplied by its opacity, over a pixel.
#[inline]
fn blend(under: u32, colour: u32, alpha: u32) -> u32 {
    // Red and blue are worked out together, with room for the carries between them.
    let scale = |v: u32| {
        let v = v * (255 - alpha) + 0x0080_0080;
        ((v + ((v >> 8) & 0x00FF_00FF)) >> 8) & 0x00FF_00FF
    };
    colour + (scale(under & 0x00FF_00FF) | scale((under >> 8) & 0xFF) << 8)
}

/// `blend` for a colour whose parts may be out of range through rounding.
#[inline]
fn blend_parts(under: u32, c: [f32; 4]) -> u32 {
    let a = (c[3] + 0.5).clamp(0.0, 255.0) as u32;
    let part = |v: f32| ((v + 0.5).max(0.0) as u32).min(a);
    blend(under, part(c[0]) << 16 | part(c[1]) << 8 | part(c[2]), a)
}

fn half(l: &Level) -> Level {
    let (w, h) = (l.w / 2, l.h / 2);
    let mut texels = Vec::with_capacity(w * h);
    for y in 0..h {
        for x in 0..w {
            let four = [(0, 0), (1, 0), (0, 1), (1, 1)].map(|(i, j)| l.texels[(2 * y + j) * l.w + 2 * x + i].to_array());
            let mean = |i: usize| (four.iter().map(|t| u32::from(t[i])).sum::<u32>() + 2) / 4;
            texels.push(Color32::from_rgba_premultiplied(mean(0) as u8, mean(1) as u8, mean(2) as u8, mean(3) as u8));
        }
    }
    Level { w, h, texels }
}

impl Level {
    /// The colour at a place between 0 and 1, mixed from the four texels around it.
    #[inline]
    fn sample(&self, u: f32, v: f32) -> [f32; 4] {
        let (x, y) = (u * self.w as f32 - 0.5, v * self.h as f32 - 0.5);
        let (left, top) = (x.floor(), y.floor());
        let (fx, fy) = (x - left, y - top);
        let texel = |dx: i32, dy: i32| {
            let x = (left as i32 + dx).clamp(0, self.w as i32 - 1) as usize;
            let y = (top as i32 + dy).clamp(0, self.h as i32 - 1) as usize;
            self.texels[y * self.w + x].to_array().map(f32::from)
        };
        // Text sits exactly on the pixels, so one texel is enough.
        let near = |f: f32| !(0.004..0.996).contains(&f);
        if near(fx) && near(fy) {
            return texel(fx.round() as i32, fy.round() as i32);
        }
        let (a, b, c, d) = (texel(0, 0), texel(1, 0), texel(0, 1), texel(1, 1));
        std::array::from_fn(|i| {
            let (up, down) = (a[i] + (b[i] - a[i]) * fx, c[i] + (d[i] - c[i]) * fx);
            up + (down - up) * fy
        })
    }
}

impl Texture {
    /// `shrink` is how many texels one pixel covers, as a power of two.
    #[inline]
    fn sample(&self, u: f32, v: f32, shrink: f32) -> [f32; 4] {
        let last = self.0.len() - 1;
        if last == 0 || shrink <= 0.0 {
            return self.0[0].sample(u, v);
        }
        let level = shrink.min(last as f32);
        let (i, part) = (level as usize, level.fract());
        let (a, b) = (self.0[i].sample(u, v), self.0[(i + 1).min(last)].sample(u, v));
        std::array::from_fn(|k| a[k] + (b[k] - a[k]) * part)
    }
}

struct Target<'a> {
    pixels: &'a mut [u32],
    width: usize,
    clip: Clip,
    texture: &'a Texture,
}

/// Where an edge crosses a row. Both triangles beside an edge get exactly the same answer, so no
/// pixel between them is left out or drawn twice.
fn crossing(a: Point, b: Point, y: f32) -> f32 {
    let (a, b) = if (a.y, a.x) <= (b.y, b.x) { (a, b) } else { (b, a) };
    a.x + (y - a.y) * ((b.x - a.x) / (b.y - a.y))
}

/// The first pixel whose centre is at or after `v`.
fn first(v: f32) -> i32 {
    (v - 0.5).ceil() as i32
}

impl Target<'_> {
    fn triangle(&mut self, corners: [Vertex; 3], scale: f32) {
        let same_colour = corners[0].color == corners[1].color && corners[0].color == corners[2].color;
        let same_place = corners[0].uv == corners[1].uv && corners[0].uv == corners[2].uv;
        if same_colour && corners[0].color == Color32::TRANSPARENT {
            return;
        }
        let mut p = corners.map(|c| {
            let [r, g, b, a] = c.color.to_array().map(f32::from);
            Point { x: c.pos.x * scale, y: c.pos.y * scale, v: [r, g, b, a, c.uv.x, c.uv.y] }
        });
        p.sort_by(|a, b| (a.y, a.x).partial_cmp(&(b.y, b.x)).unwrap_or(std::cmp::Ordering::Equal));
        let [a, b, c] = p;
        let (top, bottom) = (first(a.y).max(self.clip.y0), first(c.y).min(self.clip.y1));
        let area = (b.x - a.x) * (c.y - a.y) - (c.x - a.x) * (b.y - a.y);
        if top >= bottom || area == 0.0 {
            return;
        }
        // How each value changes per pixel to the right and down.
        let dx: [f32; 6] =
            std::array::from_fn(|i| ((b.v[i] - a.v[i]) * (c.y - a.y) - (c.v[i] - a.v[i]) * (b.y - a.y)) / area);
        let dy: [f32; 6] =
            std::array::from_fn(|i| ((c.v[i] - a.v[i]) * (b.x - a.x) - (b.v[i] - a.v[i]) * (c.x - a.x)) / area);

        let base = &self.texture.0[0];
        let tint = |c: [f32; 4], t: [f32; 4]| -> [f32; 4] { std::array::from_fn(|i| c[i] * t[i] / 255.0) };
        let colour = [a.v[0], a.v[1], a.v[2], a.v[3]];
        // Shapes without a picture use one white texel.
        let plain = same_place.then(|| base.sample(a.v[4], a.v[5]));
        let shrink = (dx[4].abs() * base.w as f32).max(dy[5].abs() * base.h as f32).max(1.0).log2();

        for y in top..bottom {
            let mid = y as f32 + 0.5;
            let long = crossing(a, c, mid);
            let short = if mid < b.y { crossing(a, b, mid) } else { crossing(b, c, mid) };
            let x0 = first(long.min(short)).max(self.clip.x0);
            let x1 = first(long.max(short)).min(self.clip.x1);
            if x0 >= x1 {
                continue;
            }
            let start = y as usize * self.width;
            let row = &mut self.pixels[start + x0 as usize..start + x1 as usize];
            let at = |i: usize, x: f32| a.v[i] + (x - a.x) * dx[i] + (mid - a.y) * dy[i];
            let left = x0 as f32 + 0.5;
            match plain {
                Some(t) if same_colour => {
                    let [r, g, b, a] = tint(colour, t).map(|v| (v + 0.5) as u32);
                    let packed = r.min(a) << 16 | g.min(a) << 8 | b.min(a);
                    if a == 255 {
                        row.fill(packed);
                    } else {
                        row.iter_mut().for_each(|p| *p = blend(*p, packed, a));
                    }
                }
                Some(t) => {
                    let mut c = tint([at(0, left), at(1, left), at(2, left), at(3, left)], t);
                    let step = tint([dx[0], dx[1], dx[2], dx[3]], t);
                    for p in row {
                        *p = blend_parts(*p, c);
                        for i in 0..4 {
                            c[i] += step[i];
                        }
                    }
                }
                None => {
                    for (n, p) in row.iter_mut().enumerate() {
                        let x = left + n as f32;
                        let t = self.texture.sample(at(4, x), at(5, x), shrink);
                        if t[3] > 0.0 {
                            let c = if same_colour { colour } else { [at(0, x), at(1, x), at(2, x), at(3, x)] };
                            *p = blend_parts(*p, tint(c, t));
                        }
                    }
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use egui::epaint::{ImageDelta, Mesh};
    use egui::{ColorImage, Rect, TextureOptions, pos2, vec2};

    fn painter(w: usize, h: usize) -> Painter {
        let mut p = Painter::default();
        p.resize(w, h);
        let mut d = TexturesDelta::default();
        let white = ColorImage::filled([1, 1], Color32::WHITE);
        d.set.entry(TextureId::default()).or_default().push(ImageDelta::full(white, TextureOptions::LINEAR));
        p.update_textures(&d);
        d.clear();
        p
    }

    fn job(mesh: Mesh, clip: Rect) -> Vec<ClippedPrimitive> {
        vec![ClippedPrimitive { clip_rect: clip, primitive: Primitive::Mesh(mesh) }]
    }

    fn whole(p: &Painter) -> Clip {
        Clip { x0: 0, y0: 0, x1: p.width as i32, y1: p.height as i32 }
    }

    const ALL: Rect = Rect { min: pos2(0.0, 0.0), max: pos2(1e4, 1e4) };

    #[test]
    fn neighbouring_triangles_cover_every_pixel_once() {
        // A see-through fan of odd slices: a gap or an overlap would show as another shade.
        let mut p = painter(200, 200);
        let mut m = Mesh::default();
        let half = Color32::from_rgba_premultiplied(100, 0, 0, 128);
        m.colored_vertex(pos2(97.3, 101.7), half);
        let n = 37;
        for i in 0..n {
            let a = i as f32 / n as f32 * std::f32::consts::TAU;
            m.colored_vertex(pos2(97.3, 101.7) + 80.0 * vec2(a.cos(), a.sin()), half);
            m.add_triangle(0, 1 + i, 1 + (i + 1) % n);
        }
        let area = whole(&p);
        p.paint(&job(m, ALL), 1.0, Color32::BLACK, area);
        let shade = 100 << 16;
        assert!(p.pixels.iter().all(|&v| v == 0 || v == shade));
        let area = p.pixels.iter().filter(|&&v| v == shade).count() as f32;
        assert!((area - 20_010.0).abs() < 200.0, "{area}");
    }

    #[test]
    fn stays_inside_the_clip_and_the_window() {
        let mut p = painter(50, 40);
        let mut m = Mesh::default();
        m.add_colored_rect(Rect::from_min_max(pos2(-900.0, -900.0), pos2(900.0, 900.0)), Color32::WHITE);
        let area = whole(&p);
        p.paint(&job(m, Rect::from_min_max(pos2(10.0, 5.0), pos2(20.0, 100.0))), 1.0, Color32::BLACK, area);
        let drawn = |x: usize, y: usize| p.pixels[y * 50 + x] == 0xFF_FFFF;
        assert!(drawn(10, 5) && drawn(19, 39) && !drawn(9, 5) && !drawn(20, 5) && !drawn(10, 4));
        assert_eq!(p.pixels.iter().filter(|v| **v != 0).count(), 10 * 35);
    }

    #[test]
    fn blending_is_exact_at_the_ends() {
        assert_eq!(blend(0x12_3456, 0, 0), 0x12_3456);
        assert_eq!(blend(0xFF_FFFF, 0x01_0203, 255), 0x01_0203);
        for a in 0..=255 {
            let v = blend(0xFF_FFFF, a << 16 | a << 8 | a, a);
            assert_eq!(v, 0xFF_FFFF, "white over white stays white at opacity {a}");
        }
    }

    #[test]
    fn parts_of_a_picture_can_be_replaced() {
        let mut p = painter(4, 4);
        let id = TextureId::User(5);
        let mut d = TexturesDelta::default();
        d.set.entry(id).or_default().push(ImageDelta::full(ColorImage::filled([4, 4], Color32::RED), TextureOptions::LINEAR));
        let green = ColorImage::filled([2, 1], Color32::GREEN);
        d.set.entry(id).or_default().push(ImageDelta::partial([1, 2], green, TextureOptions::LINEAR));
        p.update_textures(&d);
        d.clear();
        let mut m = Mesh::with_texture(id);
        let uv = Rect::from_min_max(pos2(0.0, 0.0), pos2(1.0, 1.0));
        m.add_rect_with_uv(Rect::from_min_size(pos2(0.0, 0.0), vec2(4.0, 4.0)), uv, Color32::WHITE);
        let area = whole(&p);
        p.paint(&job(m, ALL), 1.0, Color32::BLACK, area);
        let green: Vec<usize> = (0..16).filter(|&i| p.pixels[i] == 0xFF00).collect();
        assert_eq!(green, [9, 10]);
        assert_eq!(p.pixels.iter().filter(|v| **v == 0xFF_0000).count(), 14);
    }
}
